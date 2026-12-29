package quorumproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// helperEnv selects the fake Quorum behaviour when the test binary is
// re-executed as the child. It is a QUORUM_* name so the supervisor's
// passthrough hands it to the child.
const helperEnv = "QUORUM_TEST_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(runHelper(mode))
	}
	os.Exit(m.Run())
}

// runHelper is the fake `quorum serve`: it honours QUORUM_LISTEN and
// QUORUM_TOKEN_FILE the way the contract says the real one does.
func runHelper(mode string) int {
	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "fake quorum: exiting")
		return 1
	}
	if mode == "ignore-term" {
		signal.Ignore(syscall.SIGTERM)
	}
	tok, err := os.ReadFile(os.Getenv("QUORUM_TOKEN_FILE"))
	if err != nil {
		return 2
	}
	want := "Bearer " + string(tok)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if mode == "unhealthy" || mode == "ignore-term" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintln(os.Stdout, "healthz ok")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Addr: os.Getenv("QUORUM_LISTEN"), Handler: mux, ReadHeaderTimeout: time.Second}
	if mode == "ignore-term" {
		// Never exit on SIGTERM, so the supervisor must kill after grace.
		_ = srv.ListenAndServe()
		return 0
	}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM)
		<-sig
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return 3
	}
	return 0
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func fastOpts(t *testing.T, mode string) (Options, *syncBuf) {
	t.Helper()
	t.Setenv(helperEnv, mode)
	logs := &syncBuf{}
	return Options{
		Listen:             freeAddr(t),
		Command:            []string{os.Args[0]},
		RuntimeDir:         t.TempDir(),
		Logger:             slog.New(slog.NewTextHandler(logs, nil)),
		HealthInterval:     50 * time.Millisecond,
		HealthTimeout:      time.Second,
		StartupTimeout:     5 * time.Second,
		BackoffMin:         10 * time.Millisecond,
		BackoffMax:         40 * time.Millisecond,
		StableAfter:        time.Hour,
		StopGrace:          time.Second,
		UnhealthyThreshold: 2,
	}, logs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	testutil.Eventually(t, 10*time.Second, cond, "timed out waiting for %s", what)
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("want an error without a listen address")
	}
	if _, err := New(Options{Listen: "127.0.0.1:1"}); err == nil {
		t.Fatal("want an error without a binary")
	}
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("want an error when the runtime dir cannot be created")
	}
}

func TestNewArgvAndDefaults(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/opt/quorum.mjs", RuntimeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if got := strings.Join(s.argv, " "); got != "node /opt/quorum.mjs serve" {
		t.Fatalf("argv = %q", got)
	}
	if s.opts.HealthInterval != DefaultHealthInterval || s.opts.UnhealthyThreshold != DefaultUnhealthyThreshold ||
		s.opts.BackoffMax != DefaultBackoffMax || s.opts.StopGrace != DefaultStopGrace {
		t.Fatalf("defaults not applied: %+v", s.opts)
	}
	s2, err := New(Options{Listen: "127.0.0.1:1", Binary: "/opt/q.js", Node: "/usr/bin/node22", RuntimeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	if got := strings.Join(s2.argv, " "); got != "/usr/bin/node22 /opt/q.js serve" {
		t.Fatalf("argv = %q", got)
	}
	s3, err := New(Options{Listen: "127.0.0.1:1", Binary: "/usr/local/bin/quorum", RuntimeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Stop()
	if got := strings.Join(s3.argv, " "); got != "/usr/local/bin/quorum serve" {
		t.Fatalf("argv = %q", got)
	}
}

func TestRuntimeFilesAndEnv(t *testing.T) {
	t.Setenv("QUORUM_CHAT_MAX_CHARS", "1500")
	// Hive-owned: an inherited value must not bring back a second notice.
	t.Setenv("QUORUM_JOIN_NOTICE", "An inherited notice.")
	env := map[string]string{"PATH": "/bin", "HIVE_GITHUB_TOKEN": "ghp_secret", "HTTPS_PROXY": "http://proxy"}
	s, err := New(Options{
		Listen:          "127.0.0.1:8765",
		Binary:          "/q.mjs",
		VexaURL:         "https://vexa",
		VexaAPIKey:      "tenant",
		DiscordToken:    "discord",
		TranscribeURL:   "http://whisper",
		TranscribeToken: "transcribe-secret",
		TTSURL:          "http://kokoro:8880",
		TTSToken:        "tts-secret",
		TTSVoice:        "af_heart",
		TranscribeModel: "whisper-large-v3",
		TTSModel:        "kokoro-v1_0",
		RuntimeDir:      t.TempDir(),
		Getenv:          func(k string) string { return env[k] },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Token()) != 2*tokenBytes {
		t.Fatalf("token length %d", len(s.Token()))
	}
	got := map[string]string{}
	for _, kv := range s.Env() {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	if _, leaked := got["HIVE_GITHUB_TOKEN"]; leaked {
		t.Fatal("hive secrets must not reach the child")
	}
	for k, want := range map[string]string{
		"PATH": "/bin", "HTTPS_PROXY": "http://proxy", "QUORUM_LISTEN": "127.0.0.1:8765",
		"QUORUM_VEXA_URL": "https://vexa", "QUORUM_TRANSCRIBE_URL": "http://whisper", "QUORUM_CHAT_MAX_CHARS": "1500",
		"QUORUM_TTS_URL": "http://kokoro:8880", "QUORUM_TTS_VOICE": "af_heart",
		"QUORUM_TRANSCRIBE_MODEL": "whisper-large-v3", "QUORUM_TTS_MODEL": "kokoro-v1_0",
		"QUORUM_JOIN_NOTICE": "off",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	for envKey, want := range map[string]string{"QUORUM_TOKEN_FILE": s.Token(), "QUORUM_VEXA_API_KEY_FILE": "tenant", "QUORUM_DISCORD_TOKEN_FILE": "discord", "QUORUM_TRANSCRIBE_TOKEN_FILE": "transcribe-secret", "QUORUM_TTS_TOKEN_FILE": "tts-secret"} {
		path := got[envKey]
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != secretFileMode {
			t.Fatalf("%s at %s: %v %v", envKey, path, fi, err)
		}
		b, _ := os.ReadFile(path)
		if string(b) != want {
			t.Errorf("%s holds %q", envKey, b)
		}
		if filepath.Dir(path) != s.dir {
			t.Errorf("%s at %s is outside the private runtime dir %s", envKey, path, s.dir)
		}
	}
	for _, kv := range s.Env() {
		if strings.Contains(kv, "transcribe-secret") || strings.Contains(kv, "tts-secret") {
			t.Fatalf("the transcription token must reach the child only through its file, env has %q", kv)
		}
	}
	if s.TokenFile() != got["QUORUM_TOKEN_FILE"] {
		t.Fatal("TokenFile mismatch")
	}
	if fi, _ := os.Stat(s.dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime dir mode %v", fi.Mode().Perm())
	}
	if s.BaseURL() != "http://127.0.0.1:8765" {
		t.Fatal(s.BaseURL())
	}
	s.Stop()
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatal("Stop must remove the runtime dir")
	}
}

func TestOptionalEnvOmitted(t *testing.T) {
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if !slices.Contains(s.Env(), "QUORUM_JOIN_NOTICE=off") {
		t.Error("QUORUM_JOIN_NOTICE=off must be set without any option: hive posts its own consent notice")
	}
	for _, kv := range s.Env() {
		for _, k := range []string{"QUORUM_VEXA_URL=", "QUORUM_VEXA_API_KEY_FILE=", "QUORUM_DISCORD_TOKEN_FILE=", "QUORUM_TRANSCRIBE_URL=", "QUORUM_TRANSCRIBE_TOKEN_FILE=", "QUORUM_TTS_URL=", "QUORUM_TTS_TOKEN_FILE=", "QUORUM_TTS_VOICE=", "QUORUM_TRANSCRIBE_MODEL=", "QUORUM_TTS_MODEL="} {
			if strings.HasPrefix(kv, k) {
				t.Errorf("unset option leaked as %s", kv)
			}
		}
	}
}

func TestSuperviseHealthyThenStop(t *testing.T) {
	opts, logs := fastOpts(t, "serve")
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("a second Start must fail")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitHealthy(ctx); err != nil {
		t.Fatalf("WaitHealthy: %v (logs: %s)", err, logs.String())
	}
	if !s.Healthy() || !s.Status().Healthy {
		t.Fatal("want healthy")
	}
	waitFor(t, "child stdout in logs", func() bool { return strings.Contains(logs.String(), "healthz ok") })
	s.Stop()
	s.Stop()
	if s.Healthy() {
		t.Fatal("stopped supervisor must not report healthy")
	}
	if st := s.Status(); st.Restarts != 0 {
		t.Fatalf("restarts = %d", st.Restarts)
	}
}

func TestSuperviseRestartsAfterExit(t *testing.T) {
	opts, logs := fastOpts(t, "exit")
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "restarts", func() bool { return s.Status().Restarts >= 3 })
	if st := s.Status(); !strings.Contains(st.LastErr, "exited") {
		t.Fatalf("last error %q", st.LastErr)
	}
	waitFor(t, "stderr in logs", func() bool { return strings.Contains(logs.String(), "fake quorum: exiting") })
	cancel()
	s.Stop()
	short, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if err := s.WaitHealthy(short); err == nil {
		t.Fatal("never-healthy child must time out WaitHealthy")
	}
}

// hivecommons/hive#24216: something outside the supervisor (a /tmp cleaner)
// removing the private runtime directory must not leave the child unable to
// start forever with chdir no such file or directory.
func TestSuperviseRecreatesRemovedRuntimeDir(t *testing.T) {
	opts, logs := fastOpts(t, "serve")
	opts.DiscordToken = "discord-secret"
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitHealthy(ctx); err != nil {
		t.Fatalf("WaitHealthy after runtime dir removal: %v (logs: %s)", err, logs.String())
	}
	if fi, err := os.Stat(s.dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime dir not recreated with mode 0700: %v %v", fi, err)
	}
	if b, err := os.ReadFile(s.TokenFile()); err != nil || string(b) != s.token {
		t.Fatalf("token file = %q, err = %v", b, err)
	}
	if fi, err := os.Stat(s.TokenFile()); err != nil || fi.Mode().Perm() != secretFileMode {
		t.Fatalf("token file mode = %v, err = %v", fi, err)
	}
	if b, err := os.ReadFile(filepath.Join(s.dir, discordFileName)); err != nil || string(b) != "discord-secret" {
		t.Fatalf("discord token file = %q, err = %v", b, err)
	}
}

func TestSuperviseStartFailure(t *testing.T) {
	opts, _ := fastOpts(t, "serve")
	opts.Command = []string{filepath.Join(t.TempDir(), "no-such-binary")}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start error", func() bool { return strings.Contains(s.Status().LastErr, "starting quorum") })
	s.Stop()
}

func TestSuperviseStartupTimeout(t *testing.T) {
	opts, _ := fastOpts(t, "unhealthy")
	opts.StartupTimeout = 200 * time.Millisecond
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "startup timeout", func() bool { return strings.Contains(s.Status().LastErr, "not healthy within") })
	s.Stop()
}

func TestSuperviseKillsChildIgnoringSIGTERM(t *testing.T) {
	opts, _ := fastOpts(t, "ignore-term")
	opts.StartupTimeout = 200 * time.Millisecond
	opts.StopGrace = 100 * time.Millisecond
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "kill after grace", func() bool { return s.Status().Restarts >= 1 })
	s.Stop()
}

// TestSuperviseRestartsUnhealthyChild drives the "was healthy, then stopped
// answering" path against an in-process health server whose answer flips.
func TestSuperviseRestartsUnhealthyChild(t *testing.T) {
	var mu sync.Mutex
	status := http.StatusOK
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
	})}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()

	opts, _ := fastOpts(t, "")
	opts.Listen = l.Addr().String()
	opts.Command = []string{"sleep", "30"}
	opts.StableAfter = time.Millisecond
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitHealthy(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	status = http.StatusInternalServerError
	mu.Unlock()
	waitFor(t, "unhealthy restart", func() bool {
		return s.Status().Restarts >= 1 && strings.Contains(s.Status().LastErr, "health checks")
	})
	mu.Lock()
	status = http.StatusOK
	mu.Unlock()
	waitFor(t, "healthy again", s.Healthy)
	s.Stop()
}

func TestCheckBadURL(t *testing.T) {
	s := &Supervisor{baseURL: "http://bad host:1", client: http.DefaultClient}
	if err := s.check(context.Background()); err == nil {
		t.Fatal("want an error for an unparseable URL")
	}
}

func TestLogWriterSplitsAndCaps(t *testing.T) {
	logs := &syncBuf{}
	w := &logWriter{logger: slog.New(slog.NewTextHandler(logs, nil)), stream: "stderr"}
	_, _ = w.Write([]byte("one\ntw"))
	_, _ = w.Write([]byte("o\n\n"))
	_, _ = w.Write(bytes.Repeat([]byte("x"), maxLogLine+1))
	out := logs.String()
	if !strings.Contains(out, "line=one") || !strings.Contains(out, "line=two") || !strings.Contains(out, "xxxx") {
		t.Fatalf("log output %q", out)
	}
	if len(w.buf) != 0 {
		t.Fatal("oversized partial line must be flushed")
	}
}

func TestStopBeforeStart(t *testing.T) {
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s.Stop()
}

// TestHealthClientSkipsProxy pins that health checks never go through
// HTTP_PROXY, which Go does not bypass for a pod IP (#27251).
func TestHealthClientSkipsProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	tr, ok := s.client.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("health client transport = %T, want *http.Transport", s.client.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("health client has a proxy func; want none")
	}
	if s.client.Timeout != s.opts.HealthTimeout {
		t.Fatalf("health timeout = %v, want %v", s.client.Timeout, s.opts.HealthTimeout)
	}
}

// TestSuperviseFollowsNewEndpoint pins that the supervision loop does not
// depend on a child process: it supervises whatever start returns, and after a
// restart the health check and callers use the new instance's address and token
// together (#27251).
func TestSuperviseFollowsNewEndpoint(t *testing.T) {
	quorum := func(token string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	first, second := quorum("first"), quorum("second")

	opts, _ := fastOpts(t, "")
	// The child-process fields of Options are unused here: NewWithStart is
	// the seam a pod runner plugs into (#27251).
	opts.Listen, opts.Binary, opts.RuntimeDir = "", "", ""
	firstExit := make(chan error, 1)
	secondStopped := make(chan struct{})
	starts := 0
	s, err := NewWithStart(opts, func(context.Context) (*Instance, error) {
		starts++
		switch starts {
		case 1:
			return &Instance{BaseURL: first.URL, Token: "first", Exited: firstExit, Stop: func() {}}, nil
		case 2:
			return nil, errors.New("no room for the pod")
		default:
			return &Instance{BaseURL: second.URL, Token: "second", Exited: make(chan error), Stop: func() { close(secondStopped) }}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first instance healthy", s.Healthy)
	base, token, firstLive := s.Endpoint()
	if base != first.URL || token != "first" {
		t.Fatalf("endpoint = %s %s, want the first instance", base, token)
	}
	if firstLive == nil || firstLive.Err() != nil {
		t.Fatal("a running instance must be live")
	}

	firstExit <- errors.New("pod failed")
	waitFor(t, "second instance healthy", func() bool { return s.Healthy() && s.Status().Restarts == 2 })
	base, token, secondLive := s.Endpoint()
	if base != second.URL || token != "second" {
		t.Fatalf("endpoint = %s %s, want the second instance", base, token)
	}
	if firstLive.Err() == nil {
		t.Fatal("the first instance exited but is still live")
	}
	if secondLive == nil || secondLive.Err() != nil {
		t.Fatal("the second instance must be live on its own context")
	}
	if st := s.Status(); st.BaseURL != second.URL || !strings.Contains(st.LastErr, "no room for the pod") {
		t.Fatalf("status = %+v", st)
	}

	s.Stop()
	select {
	case <-secondStopped:
	default:
		t.Fatal("Stop must stop the running instance")
	}
}

// TestNewWithStartRequiresStart pins the pod-mode seam (#27251): the
// constructor refuses a nil starter, and a supervisor built from one needs
// none of the child-process options — a failed start surfaces through the
// loop's status like a child that cannot start.
func TestNewWithStartRequiresStart(t *testing.T) {
	if _, err := NewWithStart(Options{}, nil); err == nil {
		t.Fatal("NewWithStart must refuse a nil start function")
	}
	opts, _ := fastOpts(t, "")
	opts.Listen, opts.Binary, opts.RuntimeDir = "", "", ""
	s, err := NewWithStart(opts, func(context.Context) (*Instance, error) {
		return nil, errors.New("no room for the pod")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failed start to be recorded", func() bool {
		return strings.Contains(s.Status().LastErr, "no room for the pod")
	})
}

// TestSuperviseEndsLiveBeforeStop pins that callers are told to let go of an
// address before the instance is stopped, because a pod's address can be reused
// once the pod is gone, and that the ended context stays readable until the
// next start (#27251).
func TestSuperviseEndsLiveBeforeStop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	opts, _ := fastOpts(t, "")
	opts.Listen, opts.Binary, opts.RuntimeDir = "", "", ""
	var s *Supervisor
	endedAtStop := make(chan bool, 1)
	s, err := NewWithStart(opts, func(context.Context) (*Instance, error) {
		return &Instance{BaseURL: srv.URL, Token: "t", Exited: make(chan error), Stop: func() {
			_, _, live := s.Endpoint()
			endedAtStop <- live.Err() != nil
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, live := s.Endpoint(); live != nil {
		t.Fatal("nothing is live before the first start")
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "instance healthy", s.Healthy)
	s.Stop()
	if !<-endedAtStop {
		t.Fatal("the instance was stopped while its address was still live")
	}
	if _, _, live := s.Endpoint(); live.Err() == nil {
		t.Fatal("a stopped instance must not be live")
	}
}

// fakeSuExec puts a passthrough su-exec on PATH: it drops the user spec (its
// first argument) and execs the command, so the child runs as the test's own
// uid while every wrapper and delegated signal runs exactly as in production
// (#27635).
func fakeSuExec(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// sharedRuntimeDir makes a runtime directory shaped like the one the
// entrypoint provisions for the Quorum user's group: setgid, group rwx,
// world-closed (#27635).
func sharedRuntimeDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "quorum")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, os.ModeSetgid|0o770); err != nil {
		t.Fatal(err)
	}
	return dir
}

// execUserOpts returns fast options with the child running "as its own user"
// through the fake su-exec, in a provisioned runtime directory.
func execUserOpts(t *testing.T, mode string) (Options, *syncBuf) {
	t.Helper()
	fakeSuExec(t)
	opts, logs := fastOpts(t, mode)
	opts.ExecUser = "hive-hive-quorum:hive-hive-quorum"
	opts.ExecHome = filepath.Join(t.TempDir(), "home")
	opts.RuntimeDir = sharedRuntimeDir(t)
	return opts, logs
}

func TestNewValidatesExecUserOptions(t *testing.T) {
	base := Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: t.TempDir(), ExecHome: "/home/q"}
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h"}); err == nil ||
		!strings.Contains(err.Error(), "runtime dir is required") {
		t.Fatalf("want a runtime dir error, got %v", err)
	}
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", RuntimeDir: base.RuntimeDir}); err == nil ||
		!strings.Contains(err.Error(), "exec home is required") {
		t.Fatalf("want an exec home error, got %v", err)
	}
	dir := sharedRuntimeDir(t)
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h", RuntimeDir: dir, DiscordToken: "discord-secret"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if s.dir != dir {
		t.Fatalf("with an exec user the runtime dir is the provisioned dir %s, got %s", dir, s.dir)
	}
}

// TestExecUserSecretsReadableByQuorumGroupOnly pins the file half of #27635:
// with the child running as its own user, the token and secret files carry
// that user's group and mode 0640 (the group the runtime directory's setgid
// bit gives them), not the owner-only 0600 of the shared-uid mode.
func TestExecUserSecretsReadableByQuorumGroupOnly(t *testing.T) {
	dir := sharedRuntimeDir(t)
	// A file left over from an earlier write keeps its mode through
	// WriteFile's truncate; the rewrite must assert the shared mode on it.
	if err := os.WriteFile(filepath.Join(dir, tokenFileName), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h",
		RuntimeDir: dir, DiscordToken: "discord-secret"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	for _, name := range []string{tokenFileName, discordFileName} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != secretFileModeShared {
			t.Fatalf("%s mode %v, want %o", name, fi.Mode().Perm(), secretFileModeShared)
		}
	}
	// Without an exec user the secrets stay owner-only.
	s2, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", RuntimeDir: t.TempDir(), DiscordToken: "discord-secret"})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	fi, err := os.Stat(s2.TokenFile())
	if err != nil || fi.Mode().Perm() != secretFileMode {
		t.Fatalf("shared-uid token file mode %v, err %v; want %o", fi.Mode().Perm(), err, secretFileMode)
	}
}

// TestExecUserRejectsUnprovisionedRuntimeDir pins the fail-closed half of
// #27635: a missing directory is not silently recreated (a directory hive
// makes carries the shared group every agent uid holds), and a directory that
// lost the setgid bit — the bit that puts hive-written files in the Quorum
// user's group — is refused before any secret is written into it.
func TestExecUserRejectsUnprovisionedRuntimeDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h", RuntimeDir: missing}); err == nil ||
		!strings.Contains(err.Error(), "restart hive") {
		t.Fatalf("want a missing-dir error naming a restart, got %v", err)
	}
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.Mkdir(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h", RuntimeDir: plain}); err == nil ||
		!strings.Contains(err.Error(), "setgid") {
		t.Fatalf("want a setgid error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(plain, tokenFileName)); !os.IsNotExist(err) {
		t.Fatal("no secret may be written into a directory that failed the check")
	}
	world := sharedRuntimeDir(t)
	if err := os.Chmod(world, os.ModeSetgid|0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Listen: "127.0.0.1:1", Binary: "/q", ExecUser: "u:g", ExecHome: "/h", RuntimeDir: world}); err == nil ||
		!strings.Contains(err.Error(), "world-accessible") {
		t.Fatalf("want a world-accessible error, got %v", err)
	}
}

func TestQuorumRunAsWrapsWithSuExecHomeAndUmask(t *testing.T) {
	got := quorumRunAs([]string{"node", "/quorum.mjs", "serve"}, "hive-hive-quorum:hive-hive-quorum", "/var/run/hive-quorum-home")
	want := []string{"su-exec", "hive-hive-quorum:hive-hive-quorum", "env", "HOME=/var/run/hive-quorum-home",
		"sh", "-c", `umask 077 && exec "$@"`, "sh", "node", "/quorum.mjs", "serve"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// TestSuperviseExecUserLifecycle runs the whole child path with an exec user
// (#27635): the child starts through the su-exec wrapper with its own HOME,
// answers health checks, and Stop's SIGTERM reaches it through the delegated
// su-exec kill.
func TestSuperviseExecUserLifecycle(t *testing.T) {
	opts, logs := execUserOpts(t, "serve")
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitHealthy(ctx); err != nil {
		t.Fatalf("WaitHealthy: %v (logs: %s)", err, logs.String())
	}
	s.Stop()
	if s.Healthy() {
		t.Fatal("stopped supervisor must not report healthy")
	}
	if st := s.Status(); st.Restarts != 0 {
		t.Fatalf("restarts = %d (the delegated TERM must stop the child cleanly): %s", st.Restarts, st.LastErr)
	}
}

// TestSuperviseExecUserKillsAfterGrace drives the delegated-kill fallback: a
// child that ignores SIGTERM must be killed through su-exec once the stop
// grace expires, not left running because the hive uid cannot signal it.
func TestSuperviseExecUserKillsAfterGrace(t *testing.T) {
	opts, _ := execUserOpts(t, "ignore-term")
	opts.StartupTimeout = 200 * time.Millisecond
	opts.StopGrace = 100 * time.Millisecond
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "kill after grace", func() bool { return s.Status().Restarts >= 1 })
	s.Stop()
}

// TestSuperviseBeforeStart pins the start gate (#27834): no child runs until
// BeforeStart returns, an error from it is a retried failed start, and Stop
// ends a gate that is still waiting.
func TestSuperviseBeforeStart(t *testing.T) {
	opts, logs := fastOpts(t, "serve")
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	failed := false
	opts.BeforeStart = func(ctx context.Context) error {
		if !failed {
			failed = true
			return errors.New("not yet")
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	<-entered
	if st := s.Status(); st.Restarts != 1 || !strings.Contains(st.LastErr, "not yet") {
		t.Fatalf("status = %+v; want the failed gate retried once", st)
	}
	if strings.Contains(logs.String(), "quorum child started") {
		t.Fatal("the child started while the gate was closed")
	}
	close(release)
	waitFor(t, "healthy after the gate", s.Healthy)
}

func TestStopEndsWaitingBeforeStart(t *testing.T) {
	opts, _ := fastOpts(t, "serve")
	entered := make(chan struct{})
	opts.BeforeStart = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-entered
	s.Stop()
}
