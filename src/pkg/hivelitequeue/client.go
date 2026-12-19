package hivelitequeue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Relay protocol frame types this client sends and reads. They are the
// contributor relay protocol hive-lite serves on /api/contribute/ws.
const (
	frameAuthChallenge   = "auth_challenge"
	frameAuthResponse    = "auth_response"
	frameAuthOK          = "auth_ok"
	frameAuthFailed      = "auth_failed"
	frameReady           = "ready"
	frameTaskAssign      = "task_assign"
	frameTaskUnavailable = "task_unavailable"
	frameTaskAccepted    = "task_accepted"
	frameTaskDeclined    = "task_declined"
	frameTaskProgress    = "task_progress"
	frameTaskComplete    = "task_complete"
	frameTaskFailed      = "task_failed"
	frameTaskRevoke      = "task_revoke"
	frameTokenRefresh    = "token_refresh"
	framePing            = "ping"
	framePong            = "pong"
)

// Verdicts a task_complete may carry.
const (
	VerdictComplete     = "complete"
	VerdictNoWorkNeeded = "no_work_needed"
)

// DefaultTimeout bounds one round trip to hive-lite when the caller's
// context sets no deadline.
const DefaultTimeout = 30 * time.Second

// MaxFrameBytes is the largest relay frame this client reads. hive-lite caps
// its own frames at 64 KiB and advertises the cap; a larger inbound frame is
// a protocol error, not something to buffer whole.
const MaxFrameBytes = 64 << 10

// Client claims and reports work on one hive-lite spoke over its relay
// protocol. One Client is one contributor on one spoke; every method opens
// its own connection and closes it before returning.
type Client struct {
	// URL is the spoke's relay endpoint, e.g.
	// wss://school.tunaos.org/api/contribute/ws. The registration token
	// goes on the wire in the handshake, so a plain ws:// endpoint is only
	// accepted on a loopback host.
	URL string
	// RegistrationToken is the contributor's hive-lite registration token.
	// hive-lite reads the trust tier from the contributor it names.
	RegistrationToken string
	// Agent is what the claim says about the agent behind it; hive-lite
	// stamps it on the PRs it adopts.
	Agent Agent
	// Dialer replaces websocket.DefaultDialer when set (tests, proxies).
	Dialer *websocket.Dialer
	// Timeout bounds one method call when the context has no deadline.
	Timeout time.Duration
}

// Agent identifies the CLI behind a claim, as the relay reports it.
type Agent struct {
	CLIBackend      string
	Model           string
	ReasoningEffort string
}

// Lease is a claim hive-lite recorded. It is what every later call needs to
// resume the task; the GitHub token is the task-scoped credential hive-lite
// minted for the spoke repository, when its tier gets one.
type Lease struct {
	TaskID  string `json:"task_id"`
	TaskGen int    `json:"task_gen"`
	Ref
	Title  string   `json:"title,omitempty"`
	URL    string   `json:"url,omitempty"`
	Labels []string `json:"labels,omitempty"`
	// Prompt is hive-lite's task prompt: fork, branch, sign-off, closing
	// keyword, tests first.
	Prompt string `json:"prompt,omitempty"`
	// ExpiresAt is when the lease ends without a heartbeat: ClaimTTL after
	// the claim, moved forward by every successful Heartbeat.
	ExpiresAt time.Time `json:"expires_at"`
	// Spoke is the hive-lite hive_name from auth_ok.
	Spoke string `json:"spoke,omitempty"`
	// TrustTier is the contributor's tier on this spoke.
	TrustTier string `json:"trust_tier,omitempty"`
	// GitHubToken and TokenExpiresAt are the task credential, when minted.
	GitHubToken    string    `json:"-"`
	TokenExpiresAt time.Time `json:"token_expires_at,omitempty"`
}

// ErrNoWork is hive-lite's task_unavailable: nothing to lease, or this
// contributor may not take work right now. Reason is hive-lite's own word
// (no_matching_work, rate limited, tier cannot take work).
type ErrNoWork struct{ Reason string }

func (e *ErrNoWork) Error() string { return "hive-lite has no work to lease: " + e.Reason }

// ErrNotOffered is a claim for one issue answered with another: hive-lite
// offers its longest-waiting item and takes no preference. The offer was
// declined, so hive-lite will offer it again; the caller may claim Offered
// instead or wait.
type ErrNotOffered struct {
	Wanted  Ref
	Offered Ref
}

func (e *ErrNotOffered) Error() string {
	return fmt.Sprintf("hive-lite offered %s, not %s; declined", e.Offered, e.Wanted)
}

// ErrAuth is hive-lite's auth_failed.
type ErrAuth struct{ Reason string }

func (e *ErrAuth) Error() string { return "hive-lite refused the registration token: " + e.Reason }

// ErrLeaseLost is hive-lite's task_revoke on a resume: the lease expired or
// was never this contributor's. The item is back in hive-lite's pool.
type ErrLeaseLost struct {
	TaskID string
	Reason string
}

func (e *ErrLeaseLost) Error() string {
	return fmt.Sprintf("hive-lite no longer holds lease %s: %s", e.TaskID, e.Reason)
}

// ErrProtocol is a frame this client did not expect.
var ErrProtocol = errors.New("hivelitequeue: unexpected relay frame")

// frame is the subset of the relay protocol this client reads and writes.
type frame struct {
	Type              string   `json:"type"`
	Seq               int      `json:"seq,omitempty"`
	Nonce             string   `json:"nonce,omitempty"`
	ContributorID     string   `json:"contributor_id,omitempty"`
	TrustTier         string   `json:"trust_tier,omitempty"`
	HiveName          string   `json:"hive_name,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	Message           string   `json:"message,omitempty"`
	RegistrationToken string   `json:"registration_token,omitempty"`
	CLIBackend        string   `json:"cli_backend,omitempty"`
	Model             string   `json:"model,omitempty"`
	ReasoningEffort   string   `json:"reasoning_effort,omitempty"`
	TaskID            string   `json:"task_id,omitempty"`
	TaskGen           int      `json:"task_gen,omitempty"`
	Kind              string   `json:"kind,omitempty"`
	Repo              string   `json:"repo,omitempty"`
	Number            int      `json:"number,omitempty"`
	Title             string   `json:"title,omitempty"`
	URL               string   `json:"url,omitempty"`
	Labels            []string `json:"labels,omitempty"`
	Prompt            string   `json:"prompt,omitempty"`
	GitHubToken       string   `json:"github_token,omitempty"`
	TokenExpiresAt    string   `json:"token_expires_at,omitempty"`
	PRURL             string   `json:"pr_url,omitempty"`
	Verdict           string   `json:"verdict,omitempty"`
	VerdictReason     string   `json:"verdict_reason,omitempty"`
	FailureKind       string   `json:"failure_kind,omitempty"`
	FailureReason     string   `json:"failure_reason,omitempty"`
	Summary           string   `json:"summary,omitempty"`
}

// Claim leases want on the spoke. A zero want takes whatever hive-lite
// offers, which is its longest-waiting item. A want hive-lite does not offer
// is declined and reported as *ErrNotOffered; the lease is never left
// dangling on an item the caller did not ask for.
func (c *Client) Claim(ctx context.Context, want Ref) (*Lease, error) {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	s, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if err := s.send(frame{Type: frameReady}); err != nil {
		return nil, err
	}
	f, err := s.readOne(frameTaskAssign, frameTaskUnavailable)
	if err != nil {
		return nil, err
	}
	if f.Type == frameTaskUnavailable {
		return nil, &ErrNoWork{Reason: f.Reason}
	}
	offered := Ref{Repo: f.Repo, Number: f.Number}
	if !want.IsZero() && !sameRef(want, offered) {
		_ = s.send(frame{Type: frameTaskDeclined, TaskID: f.TaskID, TaskGen: f.TaskGen, Reason: "contributor asked for " + want.String()})
		// Wait for hive-lite to free the item before reporting, so the
		// caller's next claim never finds the declined offer still leased.
		_ = s.barrier(nil)
		return nil, &ErrNotOffered{Wanted: want, Offered: offered}
	}
	if err := s.send(frame{Type: frameTaskAccepted, TaskID: f.TaskID, TaskGen: f.TaskGen}); err != nil {
		return nil, err
	}
	lease := &Lease{
		TaskID: f.TaskID, TaskGen: f.TaskGen, Ref: offered,
		Title: f.Title, URL: f.URL, Labels: f.Labels, Prompt: f.Prompt,
		ExpiresAt: time.Now().Add(ClaimTTL).UTC(),
		Spoke:     s.hiveName, TrustTier: s.trustTier,
	}
	// hive-lite answers task_accepted with token_refresh when the tier gets
	// a credential, or with task_revoke when the lease is gone. Neither is
	// acknowledged otherwise, so a ping/pong orders the read: hive-lite
	// answers frames in order, so anything it had to say arrives before pong.
	if err := s.barrier(lease); err != nil {
		return nil, err
	}
	return lease, nil
}

// Heartbeat extends the lease: hive-lite ends a lease with no progress for
// ClaimTTL. Note is for hive-lite's log only; nothing is posted on the issue.
// On success lease.ExpiresAt moves to ClaimTTL from now.
func (c *Client) Heartbeat(ctx context.Context, lease *Lease, note string) error {
	return c.resumeAnd(ctx, lease, frame{Type: frameTaskProgress, Message: note})
}

// Submit reports the PR for the lease. hive-lite verifies the PR (open, on
// the spoke repository's default branch, authored by this contributor) and
// adopts it into its review and merge lanes, then ends the lease. A PR that
// fails verification still ends the lease; hive-lite logs the refusal and
// the item returns to its pool, so the caller should confirm the PR shape
// before calling.
func (c *Client) Submit(ctx context.Context, lease *Lease, prURL, summary string) error {
	if !strings.HasPrefix(prURL, "https://") {
		return fmt.Errorf("hivelitequeue: pr_url %q is not an https PR URL", prURL)
	}
	return c.resumeAnd(ctx, lease, frame{Type: frameTaskComplete, PRURL: prURL, Verdict: VerdictComplete, Summary: summary})
}

// Release gives the lease back without a PR. hive-lite records it as
// declined (not a failure against the contributor) and offers the item
// again. A noWorkNeeded release carries the verdict and reason so hive-lite
// records why the item needs nothing.
func (c *Client) Release(ctx context.Context, lease *Lease, reason string, noWorkNeeded bool) error {
	if noWorkNeeded {
		return c.resumeAnd(ctx, lease, frame{Type: frameTaskComplete, Verdict: VerdictNoWorkNeeded, VerdictReason: reason})
	}
	return c.resumeAnd(ctx, lease, frame{Type: frameTaskDeclined, Reason: reason})
}

// Fail reports the task could not be done. hive-lite counts it against the
// contributor and offers the item again. kind is the structured reason
// (missing-info, needs-decision, infra, quota-frozen, duplicate).
func (c *Client) Fail(ctx context.Context, lease *Lease, kind, reason string) error {
	return c.resumeAnd(ctx, lease, frame{Type: frameTaskFailed, FailureKind: kind, FailureReason: reason})
}

// resumeAnd reconnects, resumes the lease, sends f, and waits for hive-lite
// to have processed all of it. A task_revoke in the window means the lease
// was gone before f landed; on success the lease's expiry moves to ClaimTTL
// from now, since every frame counts as progress.
//
// The resume is two frames because the two relay handlers this client may
// meet re-adopt a lease on different ones: hive-lite's on task_accepted (and
// it answers with the task credential), the full hive's only on
// task_progress, dropping an end frame for a task the connection does not
// hold as unassigned. Sending both, task_accepted first so the credential is
// in before f, resumes under either. When f is itself task_progress there is
// nothing to add.
func (c *Client) resumeAnd(ctx context.Context, lease *Lease, f frame) error {
	if lease == nil || lease.TaskID == "" {
		return errors.New("hivelitequeue: no lease")
	}
	f.TaskID, f.TaskGen = lease.TaskID, lease.TaskGen
	ctx, cancel := c.bound(ctx)
	defer cancel()
	s, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if err := s.send(frame{Type: frameTaskAccepted, TaskID: lease.TaskID, TaskGen: lease.TaskGen}); err != nil {
		return err
	}
	if f.Type != frameTaskProgress {
		if err := s.send(frame{Type: frameTaskProgress, TaskID: lease.TaskID, TaskGen: lease.TaskGen, Message: "resuming lease"}); err != nil {
			return err
		}
	}
	if err := s.send(f); err != nil {
		return err
	}
	if err := s.barrier(lease); err != nil {
		return err
	}
	lease.ExpiresAt = time.Now().Add(ClaimTTL).UTC()
	return nil
}

func (c *Client) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	t := c.Timeout
	if t <= 0 {
		t = DefaultTimeout
	}
	return context.WithTimeout(ctx, t)
}

// session is one authenticated connection.
type session struct {
	conn      *websocket.Conn
	ctx       context.Context
	hiveName  string
	trustTier string
}

// connect dials, answers the auth challenge and returns once auth_ok is in.
func (c *Client) connect(ctx context.Context) (*session, error) {
	if c.URL == "" || c.RegistrationToken == "" {
		return nil, errors.New("hivelitequeue: URL and RegistrationToken are required")
	}
	if err := checkEndpoint(c.URL); err != nil {
		return nil, err
	}
	d := c.Dialer
	if d == nil {
		d = websocket.DefaultDialer
	}
	conn, resp, err := d.DialContext(ctx, c.URL, http.Header{})
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("hivelitequeue: dial %s: %w (HTTP %d)", c.URL, err, resp.StatusCode)
		}
		return nil, fmt.Errorf("hivelitequeue: dial %s: %w", c.URL, err)
	}
	conn.SetReadLimit(MaxFrameBytes)
	s := &session{conn: conn, ctx: ctx}
	if _, err := s.readOne(frameAuthChallenge); err != nil {
		s.close()
		return nil, err
	}
	err = s.send(frame{Type: frameAuthResponse, RegistrationToken: c.RegistrationToken,
		CLIBackend: c.Agent.CLIBackend, Model: c.Agent.Model, ReasoningEffort: c.Agent.ReasoningEffort})
	if err != nil {
		s.close()
		return nil, err
	}
	f, err := s.readOne(frameAuthOK, frameAuthFailed)
	if err != nil {
		s.close()
		return nil, err
	}
	if f.Type == frameAuthFailed {
		s.close()
		return nil, &ErrAuth{Reason: f.Reason}
	}
	s.hiveName, s.trustTier = f.HiveName, f.TrustTier
	return s, nil
}

// checkEndpoint refuses a clear-text relay endpoint off the local host: the
// registration token is a durable credential and travels in the handshake,
// so, as the reference relay does, only wss:// leaves the machine.
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("hivelitequeue: URL %q: %w", raw, err)
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("hivelitequeue: URL %q is ws:// off loopback; the registration token needs wss://", raw)
	default:
		return fmt.Errorf("hivelitequeue: URL %q is not a ws:// or wss:// endpoint", raw)
	}
}

func (s *session) close() {
	_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	_ = s.conn.Close()
}

func (s *session) send(f frame) error {
	if dl, ok := s.ctx.Deadline(); ok {
		_ = s.conn.SetWriteDeadline(dl)
	}
	if err := s.conn.WriteJSON(f); err != nil {
		return fmt.Errorf("hivelitequeue: send %s: %w", f.Type, err)
	}
	return nil
}

// readOne reads frames until one of want arrives. Pings are answered and
// token_refresh frames are skipped; anything else is ErrProtocol, except
// auth_failed and task_revoke, which are always surfaced as their errors.
func (s *session) readOne(want ...string) (frame, error) {
	for {
		if dl, ok := s.ctx.Deadline(); ok {
			_ = s.conn.SetReadDeadline(dl)
		}
		var f frame
		if err := s.conn.ReadJSON(&f); err != nil {
			return frame{}, fmt.Errorf("hivelitequeue: waiting for %s: %w", strings.Join(want, "|"), err)
		}
		for _, w := range want {
			if f.Type == w {
				return f, nil
			}
		}
		switch f.Type {
		case framePing:
			if err := s.send(frame{Type: framePong}); err != nil {
				return frame{}, err
			}
		case framePong, frameTokenRefresh:
		case frameAuthFailed:
			return frame{}, &ErrAuth{Reason: f.Reason}
		case frameTaskRevoke:
			return frame{}, &ErrLeaseLost{TaskID: f.TaskID, Reason: f.Reason}
		default:
			return frame{}, fmt.Errorf("%w: %s while waiting for %s", ErrProtocol, f.Type, strings.Join(want, "|"))
		}
	}
}

// barrier makes sure hive-lite has processed everything sent so far: it
// sends a ping and reads to the pong, surfacing a task_revoke on the way and
// recording a token_refresh on the lease.
func (s *session) barrier(lease *Lease) error {
	if err := s.send(frame{Type: framePing}); err != nil {
		return err
	}
	for {
		if dl, ok := s.ctx.Deadline(); ok {
			_ = s.conn.SetReadDeadline(dl)
		}
		var f frame
		if err := s.conn.ReadJSON(&f); err != nil {
			return fmt.Errorf("hivelitequeue: waiting for pong: %w", err)
		}
		switch f.Type {
		case framePong:
			return nil
		case frameTokenRefresh:
			if lease != nil && f.GitHubToken != "" {
				lease.GitHubToken = f.GitHubToken
				if t, err := time.Parse(time.RFC3339, f.TokenExpiresAt); err == nil {
					lease.TokenExpiresAt = t.UTC()
				}
			}
		case frameTaskRevoke:
			return &ErrLeaseLost{TaskID: f.TaskID, Reason: f.Reason}
		case framePing:
			if err := s.send(frame{Type: framePong}); err != nil {
				return err
			}
		}
	}
}

func sameRef(a, b Ref) bool {
	return a.Number == b.Number && strings.EqualFold(a.Repo, b.Repo)
}
