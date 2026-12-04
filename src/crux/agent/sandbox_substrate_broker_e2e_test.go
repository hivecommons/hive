package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

// End-to-end test of Substrate phase 3 with fakes (hivecommons/hive#17933):
// a stand-in ate-idp-server (TLS, discovery and key set), hive's real
// verifier, handler and registry behind a real TLS listener, the real
// executor and kick writer over a fake git, and a launcher that plays
// Substrate, atenet-egress and the actor: it registers the actor the way
// the Substrate launcher does, then sends requests carrying the JWT the
// gateway would inject. The real launcher's registration, EgressPolicy rule
// and template are tested in crux/sandbox.

const (
	e2eAtespace = "hive"
	e2eActor    = "hive-kick-coder-1700000000"
	e2eUID      = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"
	e2eAudience = "https://hive.example.test/substrate-broker/hive-a"
	e2eKid      = "e2e-key"
	e2eLifetime = 10 * time.Minute
)

type e2eIssuer struct {
	srv *httptest.Server
	key *ecdsa.PrivateKey
}

func newE2EIssuer(t *testing.T) *e2eIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	i := &e2eIssuer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.srv.URL, "jwks_uri": i.srv.URL + "/openid/v1/jwks"})
	})
	mux.HandleFunc("GET /openid/v1/jwks", func(w http.ResponseWriter, _ *http.Request) {
		enc := func(n []byte) string { return base64.RawURLEncoding.EncodeToString(n) }
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "kid": e2eKid, "use": "sig", "alg": "ES256", "crv": "P-256",
			"x": enc(key.X.FillBytes(make([]byte, 32))), "y": enc(key.Y.FillBytes(make([]byte, 32))),
		}}})
	})
	i.srv = httptest.NewTLSServer(mux)
	t.Cleanup(i.srv.Close)
	return i
}

// mint signs a token the way ate-api-server does, with key (nil: the
// issuer's own) and the given subject kind, actor, UID and audience.
func (i *e2eIssuer) mint(t *testing.T, key *ecdsa.PrivateKey, subKind, atespace, name, uid, aud string) string {
	t.Helper()
	if key == nil {
		key = i.key
	}
	now := time.Now()
	claims := map[string]any{
		"iss": i.srv.URL, "sub": subKind + "/" + atespace + "/" + name, "aud": []string{aud},
		"iat": now.Unix(), "nbf": now.Add(-5 * time.Minute).Unix(), "exp": now.Add(e2eLifetime).Unix(), "jti": "j",
	}
	if subKind == "worker-for-actor" {
		claims["worker-for-actor.ate.dev"] = map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid}
	} else {
		claims["actor.ate.dev"] = map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid}
	}
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256", "kid": e2eKid})
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

// e2eRunner counts real pushes on top of the broker writer's fake git.
type e2eRunner struct {
	*brokerRunner
	pushes atomic.Int32
}

func (r *e2eRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	joined := strings.Join(stripGitConfigArgs(args), " ")
	if strings.Contains(joined, "push ") && strings.Contains(joined, " origin HEAD:refs/heads/") {
		r.pushes.Add(1)
	}
	return r.brokerRunner.Run(ctx, dir, env, name, args...)
}

type e2ePRClient struct{ creates atomic.Int32 }

func (p *e2ePRClient) CreatePR(context.Context, string, string, string, string, string) (crux.PRResult, error) {
	p.creates.Add(1)
	return crux.PRResult{Number: 1, URL: "https://github.com/o/r/pull/1"}, nil
}

// e2eActorLauncher plays Substrate, atenet-egress and the actor.
type e2eActorLauncher struct {
	t      *testing.T
	actor  func(b *sandbox.BrokerLaunch)
	after  func(b *sandbox.BrokerLaunch)
	called atomic.Bool
}

func (l *e2eActorLauncher) Run(_ context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	l.called.Store(true)
	b := spec.Broker
	if b == nil {
		l.t.Error("an opted-in Substrate kick reached the launcher without a broker launch")
		return sandbox.Result{}, nil
	}
	release, err := b.Registry.Register(substratebroker.Kick{
		Atespace: e2eAtespace, Name: e2eActor, UID: e2eUID, Repo: b.Repo, Branch: b.Branch, Writer: b.Writer,
	})
	if err != nil {
		l.t.Fatal(err)
	}
	l.actor(b)
	release()
	if l.after != nil {
		l.after(b)
	}
	return sandbox.Result{Stdout: "done\n"}, nil
}

type e2eCall struct {
	path, repo, branch, token string
	body                      []byte
}

func e2eDo(t *testing.T, client *http.Client, base string, c e2eCall) (int, substratebroker.Response) {
	t.Helper()
	q := url.Values{substratebroker.RepoParam: {c.repo}, substratebroker.BranchParam: {c.branch}}
	req, err := http.NewRequest(http.MethodPost, base+c.path+"?"+q.Encode(), bytes.NewReader(c.body))
	if err != nil {
		t.Fatal(err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out substratebroker.Response
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func newE2EBroker(t *testing.T, iss *e2eIssuer, requireGateway bool) (*substratebroker.Registry, *httptest.Server, *http.Client) {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(iss.srv.Certificate())
	verifier, err := substratebroker.NewVerifier(substratebroker.VerifierOptions{
		Issuer: iss.srv.URL, Audience: e2eAudience, Atespaces: []string{e2eAtespace}, RootCAs: pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := &substratebroker.Registry{}
	h, err := substratebroker.NewHandler(substratebroker.HandlerOptions{
		Verifier: verifier, Registry: reg, RequireGatewaySVID: requireGateway, GatewaySPIFFEID: substratebroker.DefaultGatewaySPIFFEID,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	if requireGateway {
		srv.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: x509.NewCertPool()}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return reg, srv, srv.Client()
}

func TestSubstrateBrokerEndToEnd(t *testing.T) {
	iss := newE2EIssuer(t)
	reg, srv, client := newE2EBroker(t, iss, false)
	forger, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	runner := &e2eRunner{brokerRunner: &brokerRunner{}}
	runner.commits = 1
	prs := &e2ePRClient{}
	exec := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}, PRClient: prs}

	expect := func(name string, gotCode, want int) {
		if gotCode != want {
			t.Errorf("%s: status %d, want %d", name, gotCode, want)
		}
	}
	good := func() string { return iss.mint(t, nil, "actor", e2eAtespace, e2eActor, e2eUID, e2eAudience) }
	launcher := &e2eActorLauncher{t: t}
	launcher.actor = func(b *sandbox.BrokerLaunch) {
		repo, branch := b.Repo, b.Branch
		refusals := []struct {
			name string
			call e2eCall
			want int
		}{
			{"no token (the actor's own request, not through the gateway)", e2eCall{path: substratebroker.PushPath, repo: repo, branch: branch}, http.StatusUnauthorized},
			{"forged signature", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, forger, "actor", e2eAtespace, e2eActor, e2eUID, e2eAudience), nil}, http.StatusUnauthorized},
			{"another hive's audience", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, nil, "actor", e2eAtespace, e2eActor, e2eUID, "https://other-hive.test"), nil}, http.StatusUnauthorized},
			{"worker-for-actor token", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, nil, "worker-for-actor", e2eAtespace, e2eActor, e2eUID, e2eAudience), nil}, http.StatusUnauthorized},
			{"another atespace", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, nil, "actor", "other", e2eActor, e2eUID, e2eAudience), nil}, http.StatusUnauthorized},
			{"another actor", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, nil, "actor", e2eAtespace, "hive-kick-other-1", e2eUID, e2eAudience), nil}, http.StatusForbidden},
			{"a recreated actor (other UID)", e2eCall{substratebroker.PushPath, repo, branch, iss.mint(t, nil, "actor", e2eAtespace, e2eActor, "00000000-0000-0000-0000-000000000000", e2eAudience), nil}, http.StatusForbidden},
			{"another repository", e2eCall{substratebroker.PushPath, "o/other", branch, good(), nil}, http.StatusForbidden},
			{"the default branch", e2eCall{substratebroker.PushPath, repo, "main", good(), nil}, http.StatusForbidden},
			{"PR before any push", e2eCall{substratebroker.PullsPath, repo, branch, good(), []byte(`{"title":"t"}`)}, http.StatusUnprocessableEntity},
		}
		for _, r := range refusals {
			code, _ := e2eDo(t, client, srv.URL, r.call)
			expect(r.name, code, r.want)
		}
		if runner.pushes.Load() != 0 || prs.creates.Load() != 0 {
			t.Errorf("a refused request wrote: pushes %d, PRs %d", runner.pushes.Load(), prs.creates.Load())
		}
		code, resp := e2eDo(t, client, srv.URL, e2eCall{substratebroker.PushPath, repo, branch, good(), []byte(testBundle)})
		expect("push", code, http.StatusOK)
		if resp.Push == nil || resp.Push.Branch != branch {
			t.Errorf("push response %+v", resp)
		}
		code, resp = e2eDo(t, client, srv.URL, e2eCall{substratebroker.PullsPath, repo, branch, good(), []byte(`{"title":"Fix the widget","body":"Done in the sandbox."}`)})
		expect("open PR", code, http.StatusOK)
		if resp.PR == nil || resp.PR.Number != 1 {
			t.Errorf("PR response %+v", resp)
		}
	}
	launcher.after = func(b *sandbox.BrokerLaunch) {
		code, _ := e2eDo(t, client, srv.URL, e2eCall{substratebroker.PushPath, b.Repo, b.Branch, good(), []byte(testBundle)})
		expect("push after the kick ended", code, http.StatusForbidden)
	}
	exec.Launcher = launcher

	res, err := exec.Run(context.Background(), SandboxKickSpec{
		Agent: "coder", AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix",
		Org: "o", Repo: "r", WorkspaceDir: t.TempDir(), Image: "agent-image",
		Runtime:         config.SandboxRuntimeSubstrate,
		SubstrateBroker: &SubstrateBrokerInstall{Registry: reg, Host: "hive.example.test", Port: 443, Audience: e2eAudience, TokenLifetime: e2eLifetime, Atespaces: []string{e2eAtespace}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !launcher.called.Load() {
		t.Fatal("the launcher never ran")
	}
	// One push and one PR, both by the broker during the run; the post-kick
	// path found nothing new and reused them.
	if got := runner.pushes.Load(); got != 1 {
		t.Errorf("git pushes = %d, want 1", got)
	}
	if got := prs.creates.Load(); got != 1 {
		t.Errorf("PRs created = %d, want 1", got)
	}
	if res.PR == nil || res.PR.Number != 1 || res.Broker == nil || !res.Broker.Pushed {
		t.Errorf("result PR %+v broker %+v", res.PR, res.Broker)
	}
	if reg.Live() != 0 {
		t.Errorf("live kicks after the run = %d", reg.Live())
	}
}

// With the gateway check on, a request that does not present the
// atenet-egress SVID is refused even with a valid actor JWT.
func TestSubstrateBrokerEndToEndGatewaySVIDRequired(t *testing.T) {
	iss := newE2EIssuer(t)
	reg, srv, client := newE2EBroker(t, iss, true)
	w := &substrateBrokerWriter{e: &SandboxExecutor{}, state: &substrateBrokerState{}}
	release, err := reg.Register(substratebroker.Kick{Atespace: e2eAtespace, Name: e2eActor, UID: e2eUID, Repo: "o/r", Branch: "b", Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	code, _ := e2eDo(t, client, srv.URL, e2eCall{substratebroker.PushPath, "o/r", "b", iss.mint(t, nil, "actor", e2eAtespace, e2eActor, e2eUID, e2eAudience), []byte("x")})
	if code != http.StatusForbidden {
		t.Errorf("no gateway SVID: status %d, want 403", code)
	}
}
