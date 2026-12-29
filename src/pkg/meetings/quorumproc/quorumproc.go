// Package quorumproc supervises the Quorum child process (hivecommons/hive#18289,
// hivecommons/quorum docs/contract.md, quorum.contract/v1).
//
// Quorum runs inside the hive container as a child of the hive process, the
// same way hive runs the spektacular binary. It listens on loopback only and
// requires a bearer token that hive generates once per boot and hands to the
// child through QUORUM_TOKEN_FILE. Secrets Quorum needs (the Vexa tenant key,
// the optional Discord bot token, the transcription service token and the
// TTS service token) are
// written in plaintext to owner-only files in a private runtime directory
// that is removed on Stop; their durable, keystore-sealed copies stay under
// /data/secrets.
//
// Quorum parses untrusted input (Opus and DAVE frames, Discord gateway
// events), so on a hive with per-agent UID isolation it runs as its own user
// instead of the hive uid (#27635; see execuser.go and Options.ExecUser).
// Without isolation the child runs as the hive uid exactly as before.
//
// The supervisor starts Quorum, polls GET /healthz, restarts it with
// exponential backoff when it exits or stops answering, and stops it on
// shutdown. The supervision loop knows Quorum only as an instance (an address,
// a token, an exit and a stop); startChild is what makes that a child process,
// and NewWithStart accepts any other way of running one (#27251: a pod).
package quorumproc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultNode is the interpreter for a .mjs/.js Quorum bundle.
	DefaultNode = "node"
	// DefaultHealthInterval is how often the supervisor polls /healthz.
	DefaultHealthInterval = 10 * time.Second
	// DefaultHealthTimeout bounds one /healthz request.
	DefaultHealthTimeout = 3 * time.Second
	// DefaultUnhealthyThreshold is how many consecutive failed health checks
	// of a child that was healthy make the supervisor restart it.
	DefaultUnhealthyThreshold = 3
	// DefaultStartupTimeout is how long a new child may take to answer
	// /healthz before it is restarted.
	DefaultStartupTimeout = 60 * time.Second
	// DefaultBackoffMin is the first restart delay.
	DefaultBackoffMin = time.Second
	// DefaultBackoffMax caps the restart delay.
	DefaultBackoffMax = time.Minute
	// DefaultStableAfter is how long a child must stay healthy before the
	// restart backoff resets.
	DefaultStableAfter = 2 * time.Minute
	// DefaultStopGrace is how long a child gets after SIGTERM before it is
	// killed.
	DefaultStopGrace = 10 * time.Second

	tokenBytes     = 32
	secretFileMode = 0o600
	tokenFileName  = "token"
	// The secret file names; secretFileModeShared (execuser.go) is the mode
	// they get when the child runs as its own user.
	vexaKeyFileName = "vexa_api_key"
	discordFileName = "discord_token"
	// transcribeTokenFileName holds the transcription service bearer token
	// (QUORUM_TRANSCRIBE_TOKEN_FILE).
	transcribeTokenFileName = "transcribe_token"
	// ttsTokenFileName holds the TTS service bearer token
	// (QUORUM_TTS_TOKEN_FILE).
	ttsTokenFileName = "tts_token"
)

// passthroughEnv are the parent environment variables the child inherits.
// Everything else (GitHub tokens, hive secrets) is withheld; Quorum gets
// only what the contract names plus what node needs to run and reach the
// network through the pod's proxy.
var passthroughEnv = []string{
	"PATH", "HOME", "TZ", "LANG", "LC_ALL", "TMPDIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
}

// Options configures a Supervisor.
type Options struct {
	// Binary is the Quorum bundle (.mjs/.js, run through Node) or an
	// executable. Required.
	Binary string
	// Node is the interpreter for a bundle. Empty means DefaultNode.
	Node string
	// Listen is the loopback host:port (QUORUM_LISTEN). Required.
	Listen string
	// VexaURL is QUORUM_VEXA_URL. Empty leaves it unset.
	VexaURL string
	// VexaAPIKey is the plaintext tenant key written to
	// QUORUM_VEXA_API_KEY_FILE. Empty leaves it unset.
	VexaAPIKey string
	// DiscordToken is written to QUORUM_DISCORD_TOKEN_FILE. Empty leaves
	// it unset (Discord tools answer platform_unavailable).
	DiscordToken string
	// TranscribeURL is QUORUM_TRANSCRIBE_URL. Empty leaves it unset.
	TranscribeURL string
	// TranscribeToken is the plaintext transcription service token written
	// to QUORUM_TRANSCRIBE_TOKEN_FILE. Empty leaves it unset.
	TranscribeToken string
	// TTSURL is QUORUM_TTS_URL, the Kokoro service Discord speech uses.
	// Empty leaves it unset.
	TTSURL string
	// TTSToken is the plaintext TTS service token written to
	// QUORUM_TTS_TOKEN_FILE. Empty leaves it unset.
	TTSToken string
	// TTSVoice is QUORUM_TTS_VOICE, the default voice id (the persona's
	// voice). Empty leaves it unset.
	TTSVoice string
	// TranscribeModel is QUORUM_TRANSCRIBE_MODEL, the model the
	// transcription service is asked to use. Empty leaves it unset, so
	// Quorum keeps its own default.
	TranscribeModel string
	// TTSModel is QUORUM_TTS_MODEL, the model the text-to-speech service
	// is asked to use. Empty leaves it unset, so Quorum keeps its own
	// default.
	TTSModel string
	// RuntimeDir is the parent of the private runtime directory. Empty means
	// os.TempDir(). With ExecUser set it is the entrypoint-provisioned
	// runtime directory itself (see ExecUser).
	RuntimeDir string
	// ExecUser is the su-exec "user:group" spec the child runs as when the
	// hive has per-agent UID isolation, for example
	// "hive-hive-quorum:hive-hive-quorum" (#27635). Empty — every hive
	// without isolation — runs the child as the hive uid, exactly as before.
	// With it set, the secret files are written 0640 for that user's private
	// group, RuntimeDir must name the directory the entrypoint provisioned
	// (dev-owned, that group, setgid), and the child is stopped through
	// su-exec as that user.
	ExecUser string
	// ExecHome is the HOME handed to the run-as child through the su-exec
	// wrapper (su-exec resets HOME from passwd). Required with ExecUser.
	ExecHome string
	// BeforeStart, when set, runs before every child start and holds it until
	// it returns; an error is a failed start, retried with backoff. Hive uses
	// it to wait for the egress proxy an isolated child depends on (#27834).
	// The startup timeout begins after it.
	BeforeStart func(ctx context.Context) error
	// Logger receives lifecycle events and the child's stderr. Nil discards.
	Logger *slog.Logger

	HealthInterval     time.Duration
	HealthTimeout      time.Duration
	UnhealthyThreshold int
	StartupTimeout     time.Duration
	BackoffMin         time.Duration
	BackoffMax         time.Duration
	StableAfter        time.Duration
	StopGrace          time.Duration

	// Command overrides the argv used to start the child (tests).
	Command []string
	// Getenv overrides os.Getenv for the passthrough environment (tests).
	Getenv func(string) string
}

// Instance is one running Quorum, however it was started: where it answers,
// its bearer token, a channel that delivers one value when it ends on its own,
// and a stop that ends it. New builds one around a child process; a starter
// for another layout (a pod, #27251) returns these instead.
type Instance struct {
	// BaseURL and Token are where this Quorum answers and its bearer token.
	BaseURL string
	Token   string
	// Exited delivers one value when Quorum ends on its own.
	Exited <-chan error
	// Stop ends Quorum and returns once it is gone. It is called at most
	// once, and not after Exited delivered.
	Stop func()
}

// Supervisor owns one Quorum.
type Supervisor struct {
	opts   Options
	argv   []string
	dir    string
	env    []string
	client *http.Client
	logger *slog.Logger
	// start starts one Quorum. New sets startChild; NewWithStart takes any
	// other starter.
	start StartFunc
	// childToken is the per-boot token handed to every child.
	childToken string

	mu sync.Mutex
	// baseURL, token and live are the current instance's; they change
	// together. live ends when hive stops the instance or it exits; it is
	// nil before the first start.
	baseURL  string
	token    string
	live     context.Context
	envMu    sync.RWMutex
	healthy  bool
	restarts int
	lastErr  string
	started  bool
	cancel   context.CancelFunc
	done     chan struct{}
	healthCh chan struct{}
}

// Status is a snapshot of the supervisor for the dashboard and logs.
type Status struct {
	Healthy  bool   `json:"healthy"`
	Restarts int    `json:"restarts"`
	LastErr  string `json:"last_error,omitempty"`
	BaseURL  string `json:"base_url"`
}

func durOr(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// StartFunc starts one Quorum and reports the instance that runs it. A start
// that fails returns an error; the supervision loop retries with backoff.
// The pod mode (#27251) supplies one; New's child process is the other.
type StartFunc func(ctx context.Context) (*Instance, error)

// New validates opts, generates the per-boot bearer token and writes the
// runtime files. Nothing is started until Start.
func New(opts Options) (*Supervisor, error) {
	if strings.TrimSpace(opts.Listen) == "" {
		return nil, errors.New("quorumproc: listen address is required")
	}
	argv := opts.Command
	if len(argv) == 0 {
		if strings.TrimSpace(opts.Binary) == "" {
			return nil, errors.New("quorumproc: quorum binary is required")
		}
		argv = []string{opts.Binary, "serve"}
		if ext := strings.ToLower(filepath.Ext(opts.Binary)); ext == ".mjs" || ext == ".js" {
			node := opts.Node
			if node == "" {
				node = DefaultNode
			}
			argv = []string{node, opts.Binary, "serve"}
		}
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	// Without an exec user the runtime directory is a fresh private temp
	// directory. With one it is the directory the entrypoint provisioned for
	// the Quorum user's group: hive cannot recreate that itself (a directory
	// hive makes carries hive's own shared group), so it is used as named and
	// checked before anything is written into it.
	var dir string
	if opts.ExecUser != "" {
		if strings.TrimSpace(opts.RuntimeDir) == "" {
			return nil, errors.New("quorumproc: runtime dir is required with an exec user")
		}
		if strings.TrimSpace(opts.ExecHome) == "" {
			return nil, errors.New("quorumproc: exec home is required with an exec user")
		}
		dir = opts.RuntimeDir
	} else {
		dir, err = os.MkdirTemp(opts.RuntimeDir, "hive-quorum-")
		if err != nil {
			return nil, fmt.Errorf("quorumproc: creating runtime dir: %w", err)
		}
	}
	s := newSupervisor(opts, nil)
	s.argv = argv
	s.childToken = token
	s.baseURL = "http://" + s.opts.Listen
	s.token = token
	s.dir = dir
	s.start = s.startChild
	if opts.ExecUser != "" {
		if err := s.checkExecRuntimeDir(); err != nil {
			return nil, err
		}
	}
	if err := s.writeRuntimeFiles(); err != nil {
		if opts.ExecUser == "" {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	return s, nil
}

// NewWithStart builds a Supervisor whose Quorum instances come from start
// instead of a child process (#27251: Quorum in its own pod, started by a
// pod runner). The child-process fields of Options (Binary, Listen, the
// credentials and RuntimeDir) are the starter's to consume; the loop reads
// only the timeouts, thresholds and Logger, which keep their defaults when
// unset. Nothing is started until Start.
func NewWithStart(opts Options, start StartFunc) (*Supervisor, error) {
	if start == nil {
		return nil, errors.New("quorumproc: start function is required")
	}
	return newSupervisor(opts, start), nil
}

// newSupervisor applies the loop's defaults and builds the Supervisor with
// the given start (nil leaves it for New to set to the child process).
func newSupervisor(opts Options, start StartFunc) *Supervisor {
	opts.HealthInterval = durOr(opts.HealthInterval, DefaultHealthInterval)
	opts.HealthTimeout = durOr(opts.HealthTimeout, DefaultHealthTimeout)
	opts.StartupTimeout = durOr(opts.StartupTimeout, DefaultStartupTimeout)
	opts.BackoffMin = durOr(opts.BackoffMin, DefaultBackoffMin)
	opts.BackoffMax = durOr(opts.BackoffMax, DefaultBackoffMax)
	opts.StableAfter = durOr(opts.StableAfter, DefaultStableAfter)
	opts.StopGrace = durOr(opts.StopGrace, DefaultStopGrace)
	if opts.UnhealthyThreshold <= 0 {
		opts.UnhealthyThreshold = DefaultUnhealthyThreshold
	}
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Supervisor{
		opts:     opts,
		client:   &http.Client{Timeout: opts.HealthTimeout, Transport: noProxyTransport()},
		logger:   logger,
		healthCh: make(chan struct{}),
		start:    start,
	}
}

func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("quorumproc: generating token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// writeRuntimeFiles writes the token and secrets and builds the child env.
func (s *Supervisor) writeRuntimeFiles() error {
	var env []string
	for _, k := range passthroughEnv {
		if v := s.opts.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	// QUORUM_* tunables an operator set on hive (the contract's numeric
	// limits) pass through; the ones below are hive-owned and win.
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "QUORUM_") {
			env = append(env, kv)
		}
	}
	// With the child running as its own user, the secrets are readable by
	// that user's private group alone; without one they stay owner-only.
	var mode os.FileMode = secretFileMode
	if s.opts.ExecUser != "" {
		mode = secretFileModeShared
	}
	write := func(name, value string) (string, error) {
		path := filepath.Join(s.dir, name)
		if err := os.WriteFile(path, []byte(value), mode); err != nil {
			return "", fmt.Errorf("quorumproc: writing %s: %w", name, err)
		}
		// WriteFile's mode applies only at creation, so a file that exists
		// with a wider mode keeps it: assert the mode on every rewrite.
		if err := os.Chmod(path, mode); err != nil {
			return "", fmt.Errorf("quorumproc: chmod %s: %w", name, err)
		}
		return path, nil
	}
	tokenPath, err := write(tokenFileName, s.childToken)
	if err != nil {
		return err
	}
	env = append(env, "QUORUM_LISTEN="+s.opts.Listen, "QUORUM_TOKEN_FILE="+tokenPath)
	// Hive posts its own notice (meetings.consent_text), so Quorum's default
	// join notice (v0.8.0 and later) stays off whatever hive's environment
	// says: one notice, configured in one place (#27499).
	env = append(env, "QUORUM_JOIN_NOTICE=off")
	if s.opts.VexaURL != "" {
		env = append(env, "QUORUM_VEXA_URL="+s.opts.VexaURL)
	}
	if s.opts.VexaAPIKey != "" {
		p, err := write(vexaKeyFileName, s.opts.VexaAPIKey)
		if err != nil {
			return err
		}
		env = append(env, "QUORUM_VEXA_API_KEY_FILE="+p)
	}
	if s.opts.DiscordToken != "" {
		p, err := write(discordFileName, s.opts.DiscordToken)
		if err != nil {
			return err
		}
		env = append(env, "QUORUM_DISCORD_TOKEN_FILE="+p)
	}
	if s.opts.TranscribeURL != "" {
		env = append(env, "QUORUM_TRANSCRIBE_URL="+s.opts.TranscribeURL)
	}
	if s.opts.TranscribeToken != "" {
		p, err := write(transcribeTokenFileName, s.opts.TranscribeToken)
		if err != nil {
			return err
		}
		env = append(env, "QUORUM_TRANSCRIBE_TOKEN_FILE="+p)
	}
	if s.opts.TTSURL != "" {
		env = append(env, "QUORUM_TTS_URL="+s.opts.TTSURL)
	}
	if s.opts.TTSToken != "" {
		p, err := write(ttsTokenFileName, s.opts.TTSToken)
		if err != nil {
			return err
		}
		env = append(env, "QUORUM_TTS_TOKEN_FILE="+p)
	}
	if s.opts.TTSVoice != "" {
		env = append(env, "QUORUM_TTS_VOICE="+s.opts.TTSVoice)
	}
	if s.opts.TranscribeModel != "" {
		env = append(env, "QUORUM_TRANSCRIBE_MODEL="+s.opts.TranscribeModel)
	}
	if s.opts.TTSModel != "" {
		env = append(env, "QUORUM_TTS_MODEL="+s.opts.TTSModel)
	}
	s.envMu.Lock()
	s.env = env
	s.envMu.Unlock()
	return nil
}

// Endpoint returns the current Quorum's base URL and bearer token as one pair,
// and a context that ends when that Quorum does. All three can change when
// Quorum is restarted, so callers must ask again for each request instead of
// keeping them, and must drop a request once live ends: a pod's address can
// then go to another pod (#27251). Between a stop and the next start Endpoint
// still returns the stopped Quorum, with live ended. live is nil before the
// first start. The token is a secret; never log it.
func (s *Supervisor) Endpoint() (baseURL, token string, live context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseURL, s.token, s.live
}

func (s *Supervisor) setEndpoint(baseURL, token string, live context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.baseURL, s.token, s.live = baseURL, token, live
}

// BaseURL is the current Quorum's base URL (http://<listen> for a child).
// Tests use it today; the pod runner planned for #27251 is expected to need
// it.
func (s *Supervisor) BaseURL() string {
	baseURL, _, _ := s.Endpoint()
	return baseURL
}

// Token is the current Quorum's bearer token. A secret; never log it. Tests
// use it today; the pod runner planned for #27251 is expected to need it.
func (s *Supervisor) Token() string {
	_, token, _ := s.Endpoint()
	return token
}

// TokenFile is the path of the token file (0600, or 0640 for the Quorum
// user's group when the child runs as its own user).
func (s *Supervisor) TokenFile() string { return filepath.Join(s.dir, tokenFileName) }

// Env returns a copy of the child's environment (tests and diagnostics; it
// holds file paths, never secret values).
func (s *Supervisor) Env() []string {
	s.envMu.RLock()
	defer s.envMu.RUnlock()
	return append([]string(nil), s.env...)
}

// Status returns a snapshot.
func (s *Supervisor) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Healthy: s.healthy, Restarts: s.restarts, LastErr: s.lastErr, BaseURL: s.baseURL}
}

// Healthy reports whether the last health check passed.
func (s *Supervisor) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthy
}

// WaitHealthy blocks until the child first answers /healthz or ctx ends.
func (s *Supervisor) WaitHealthy(ctx context.Context) error {
	select {
	case <-s.healthCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Start launches the supervision loop. It returns at once; the loop runs
// until ctx ends or Stop is called. Start may be called once.
func (s *Supervisor) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("quorumproc: already started")
	}
	s.started = true
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go s.loop(ctx)
	return nil
}

// Stop stops the child and removes the runtime directory. Safe to call more
// than once and before Start.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	_ = os.RemoveAll(s.dir)
}

func (s *Supervisor) setHealthy(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok && !s.healthy {
		select {
		case <-s.healthCh:
		default:
			close(s.healthCh)
		}
	}
	s.healthy = ok
}

func (s *Supervisor) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastErr = err.Error()
}

func (s *Supervisor) loop(ctx context.Context) {
	defer close(s.done)
	backoff := s.opts.BackoffMin
	for {
		healthySince, err := s.runOnce(ctx)
		s.setHealthy(false)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.setErr(err)
		}
		if !healthySince.IsZero() && time.Since(healthySince) >= s.opts.StableAfter {
			backoff = s.opts.BackoffMin
		}
		s.mu.Lock()
		s.restarts++
		s.mu.Unlock()
		s.logger.Warn("[meetings] quorum child stopped; restarting", "error", err, "backoff", backoff.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > s.opts.BackoffMax {
			backoff = s.opts.BackoffMax
		}
	}
}

// startChild runs Quorum as a child process of hive.
func (s *Supervisor) startChild(ctx context.Context) (*Instance, error) {
	if s.opts.BeforeStart != nil {
		if err := s.opts.BeforeStart(ctx); err != nil {
			return nil, fmt.Errorf("waiting to start quorum: %w", err)
		}
	}
	if err := s.ensureRuntimeFiles(); err != nil {
		return nil, fmt.Errorf("preparing quorum runtime: %w", err)
	}
	s.envMu.RLock()
	env := append([]string(nil), s.env...)
	s.envMu.RUnlock()
	argv := s.argv
	if s.opts.ExecUser != "" {
		argv = quorumRunAs(argv, s.opts.ExecUser, s.opts.ExecHome)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Dir = s.dir
	cmd.Stdout = &logWriter{logger: s.logger, stream: "stdout"}
	cmd.Stderr = &logWriter{logger: s.logger, stream: "stderr"}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting quorum: %w", err)
	}
	s.logger.Info("[meetings] quorum child started", "pid", cmd.Process.Pid, "listen", s.opts.Listen, "user", s.opts.ExecUser)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	stop := func() {
		s.signalChild(cmd, syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(s.opts.StopGrace):
			s.signalChild(cmd, syscall.SIGKILL)
			<-exited
		}
	}
	return &Instance{BaseURL: "http://" + s.opts.Listen, Token: s.childToken, Exited: exited, Stop: stop}, nil
}

// runOnce starts one Quorum and supervises it until it exits, stops answering
// health checks, or ctx ends. It returns when Quorum became healthy (zero
// if never) and why it stopped.
func (s *Supervisor) runOnce(ctx context.Context) (time.Time, error) {
	inst, err := s.start(ctx)
	if err != nil {
		return time.Time{}, err
	}
	live, end := context.WithCancel(context.Background())
	defer end()
	s.setEndpoint(inst.BaseURL, inst.Token, live)
	// Callers let go of the address before the stop, not after it: a pod's
	// address is free to be reused as soon as the pod is gone.
	stop := func() {
		end()
		inst.Stop()
	}

	var healthySince time.Time
	failures := 0
	startDeadline := time.Now().Add(s.opts.StartupTimeout)
	tick := time.NewTicker(s.healthPollInterval())
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			stop()
			return healthySince, nil
		case err := <-inst.Exited:
			return healthySince, fmt.Errorf("quorum exited: %v", err)
		case <-tick.C:
			err := s.check(ctx)
			if err == nil {
				failures = 0
				if healthySince.IsZero() {
					healthySince = time.Now()
					s.logger.Info("[meetings] quorum healthy", "url", inst.BaseURL)
					tick.Reset(s.opts.HealthInterval)
				}
				s.setHealthy(true)
				continue
			}
			if healthySince.IsZero() {
				if time.Now().After(startDeadline) {
					stop()
					return time.Time{}, fmt.Errorf("quorum not healthy within %s: %w", s.opts.StartupTimeout, err)
				}
				continue
			}
			s.setHealthy(false)
			failures++
			if failures >= s.opts.UnhealthyThreshold {
				stop()
				return healthySince, fmt.Errorf("quorum failed %d health checks: %w", failures, err)
			}
		}
	}
}

// ensureRuntimeFiles recreates the private runtime directory and rewrites the
// token and secret files before each child start. The child needs the
// directory as its working directory and QUORUM_TOKEN_FILE (and any secret
// files) to start; if something outside the supervisor removes the directory
// (for example a /tmp cleaner), leaving it missing puts the supervisor in a
// permanent "starting quorum: chdir ...: no such file or directory" restart
// loop that also files an unclassified_error_repeated fleet report
// (hivecommons/hive#24216). Rewriting every file is cheap and also restores a
// directory whose contents were partially removed.
//
// With an exec user there is nothing to recreate: the directory the entrypoint
// provisioned carries the Quorum user's private group, and one hive makes
// itself carries the shared group every agent uid holds — files written into
// it would be readable by every agent. A missing or re-grouped directory is an
// error naming the fix instead (#27635); unlike the /tmp cleaner case nothing
// on a running hive removes it.
func (s *Supervisor) ensureRuntimeFiles() error {
	if s.opts.ExecUser != "" {
		return s.ensureExecRuntimeFiles()
	}
	fi, err := os.Lstat(s.dir)
	recreated := false
	switch {
	case err == nil:
		if !fi.IsDir() {
			return fmt.Errorf("quorumproc: runtime path %s is not a directory", s.dir)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("quorumproc: recreating runtime dir: %w", err)
		}
		recreated = true
	default:
		return fmt.Errorf("quorumproc: checking runtime dir: %w", err)
	}
	if err := s.writeRuntimeFiles(); err != nil {
		return err
	}
	if recreated {
		s.logger.Info("[meetings] quorum runtime dir recreated", "dir", s.dir)
	}
	return nil
}

// healthPollInterval polls faster while waiting for the first healthy
// answer, so a fresh child is usable quickly.
func (s *Supervisor) healthPollInterval() time.Duration {
	const startupPollDivisor = 10
	return max(s.opts.HealthInterval/startupPollDivisor, time.Millisecond)
}

func (s *Supervisor) check(ctx context.Context) error {
	baseURL, token, _ := s.Endpoint()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/healthz", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz answered %d", resp.StatusCode)
	}
	return nil
}

// logWriter forwards child output to the logger line by line.
type logWriter struct {
	logger *slog.Logger
	stream string
	mu     sync.Mutex
	buf    []byte
}

// maxLogLine bounds one buffered child output line.
const maxLogLine = 8 << 10

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			if len(w.buf) > maxLogLine {
				w.emit(w.buf)
				w.buf = w.buf[:0]
			}
			return len(p), nil
		}
		w.emit(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
}

func (w *logWriter) emit(line []byte) {
	if s := strings.TrimSpace(string(line)); s != "" {
		w.logger.Info("[meetings] quorum", "stream", w.stream, "line", s)
	}
}

// noProxyTransport is Go's default transport with the proxy turned off, so
// health checks go straight to Quorum and never to HTTP_PROXY. Go exempts
// loopback already; a pod IP is not exempt (#27251).
func noProxyTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}
