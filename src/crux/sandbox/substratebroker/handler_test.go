package substratebroker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testRepo   = "hivecommons/widgets"
	testBranch = "hive/coder/20261201-120000"
	goodToken  = "good.token.value"
)

// fakeVerifier accepts goodToken as the test actor and refuses the rest.
type fakeVerifier struct{ id Identity }

func (f fakeVerifier) Verify(_ context.Context, raw string) (Identity, error) {
	if raw != goodToken {
		return Identity{}, ErrSignature
	}
	return f.id, nil
}

// fakeWriter records what reached it.
type fakeWriter struct {
	pushes, prs atomic.Int32
	body        atomic.Value // string
	block       chan struct{}
	started     chan struct{}
	startOnce   sync.Once
	sawCancel   chan struct{}
	proceed     chan struct{}
	unwound     atomic.Bool
	err         error
}

func (f *fakeWriter) Push(ctx context.Context, bundle io.Reader) (PushResult, error) {
	f.pushes.Add(1)
	if f.started != nil {
		f.startOnce.Do(func() { close(f.started) })
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			// A cancelled write unwinds only when the test lets it, so a
			// release that did not wait for it would be seen.
			if f.sawCancel != nil {
				close(f.sawCancel)
			}
			if f.proceed != nil {
				<-f.proceed
			}
			f.unwound.Store(true)
			return PushResult{}, ctx.Err()
		}
	}
	data, err := io.ReadAll(bundle)
	if err != nil {
		return PushResult{}, err
	}
	f.body.Store(string(data))
	if f.err != nil {
		return PushResult{}, f.err
	}
	return PushResult{Branch: testBranch, SHA: strings.Repeat("a", 40)}, nil
}

func (f *fakeWriter) OpenPR(_ context.Context, req PRRequest) (PRResult, error) {
	f.prs.Add(1)
	if f.err != nil {
		return PRResult{}, f.err
	}
	return PRResult{Number: 7, URL: "https://github.com/" + testRepo + "/pull/7"}, nil
}

func testIdentity() Identity {
	return Identity{Atespace: testAtespace, Name: testActor, UID: testUID, Expiry: time.Now().Add(time.Minute)}
}

func testKick(w Writer) Kick {
	return Kick{Atespace: testAtespace, Name: testActor, UID: testUID, Repo: testRepo, Branch: testBranch, Writer: w}
}

func newTestHandler(t *testing.T, reg *Registry, mut func(*HandlerOptions)) http.Handler {
	t.Helper()
	opts := HandlerOptions{Verifier: fakeVerifier{id: testIdentity()}, Registry: reg, MaxBundleBytes: 1024}
	if mut != nil {
		mut(&opts)
	}
	h, err := NewHandler(opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func brokerRequest(method, path, repo, branch, token, body string) *http.Request {
	target := path + "?" + RepoParam + "=" + repo + "&" + BranchParam + "=" + branch
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func serve(h http.Handler, r *http.Request) (int, Response) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var resp Response
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp
}

func TestHandlerPushesForTheLiveKick(t *testing.T) {
	var reg Registry
	w := &fakeWriter{}
	release, err := reg.Register(testKick(w))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h := newTestHandler(t, &reg, nil)
	code, resp := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "BUNDLE"))
	if code != http.StatusOK || !resp.OK || resp.Push == nil || resp.Push.SHA == "" {
		t.Fatalf("push: %d %+v", code, resp)
	}
	if got, _ := w.body.Load().(string); got != "BUNDLE" {
		t.Errorf("writer saw body %q", got)
	}
	code, resp = serve(h, brokerRequest(http.MethodPost, PullsPath, testRepo, "refs/heads/"+testBranch, goodToken, `{"title":"t","body":"b"}`))
	if code != http.StatusOK || resp.PR == nil || resp.PR.Number != 7 {
		t.Fatalf("pulls: %d %+v", code, resp)
	}
}

// Every refusal answers before the writer is reached.
func TestHandlerRefusesBeforeWriting(t *testing.T) {
	var reg Registry
	w := &fakeWriter{}
	release, err := reg.Register(testKick(w))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h := newTestHandler(t, &reg, nil)
	cases := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"unknown path", brokerRequest(http.MethodPost, "/v1/merge", testRepo, testBranch, goodToken, ""), http.StatusNotFound},
		{"GET", brokerRequest(http.MethodGet, PushPath, testRepo, testBranch, goodToken, ""), http.StatusMethodNotAllowed},
		{"no token", brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, "", "x"), http.StatusUnauthorized},
		{"bad token", brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, "forged", "x"), http.StatusUnauthorized},
		{"other repo", brokerRequest(http.MethodPost, PushPath, "hivecommons/other", testBranch, goodToken, "x"), http.StatusForbidden},
		{"no repo", brokerRequest(http.MethodPost, PushPath, "", testBranch, goodToken, "x"), http.StatusForbidden},
		{"other branch", brokerRequest(http.MethodPost, PushPath, testRepo, "main", goodToken, "x"), http.StatusForbidden},
		{"branch prefix", brokerRequest(http.MethodPost, PushPath, testRepo, testBranch+"-x", goodToken, "x"), http.StatusForbidden},
		{"no branch", brokerRequest(http.MethodPost, PullsPath, testRepo, "", goodToken, `{}`), http.StatusForbidden},
	}
	for _, tc := range cases {
		if code, resp := serve(h, tc.req); code != tc.want || resp.OK {
			t.Errorf("%s: %d %+v, want %d", tc.name, code, resp, tc.want)
		}
	}
	if w.pushes.Load() != 0 || w.prs.Load() != 0 {
		t.Errorf("the writer was reached %d/%d times", w.pushes.Load(), w.prs.Load())
	}
}

// The token must name this kick's actor: another actor, another incarnation
// (UID) of the same name, or an ended kick is refused.
func TestHandlerRequiresTheLiveActor(t *testing.T) {
	w := &fakeWriter{}
	for name, id := range map[string]Identity{
		"another actor":     {Atespace: testAtespace, Name: "hive-kick-other-1", UID: testUID},
		"another atespace":  {Atespace: "elsewhere", Name: testActor, UID: testUID},
		"recreated actor":   {Atespace: testAtespace, Name: testActor, UID: "11111111-2222-3333-4444-555555555555"},
		"empty incarnation": {Atespace: testAtespace, Name: testActor},
	} {
		var reg Registry
		release, err := reg.Register(testKick(w))
		if err != nil {
			t.Fatal(err)
		}
		h := newTestHandler(t, &reg, func(o *HandlerOptions) { o.Verifier = fakeVerifier{id: id} })
		if code, _ := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, code)
		}
		release()
	}
	var reg Registry
	release, _ := reg.Register(testKick(w))
	release()
	release() // idempotent
	h := newTestHandler(t, &reg, nil)
	if code, _ := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")); code != http.StatusForbidden {
		t.Errorf("ended kick: %d, want 403", code)
	}
	if w.pushes.Load() != 0 {
		t.Errorf("the writer was reached %d times", w.pushes.Load())
	}
}

func TestHandlerGatewaySVIDFlag(t *testing.T) {
	var reg Registry
	w := &fakeWriter{}
	release, _ := reg.Register(testKick(w))
	defer release()
	if _, err := NewHandler(HandlerOptions{Verifier: fakeVerifier{}, Registry: &reg, RequireGatewaySVID: true}); err == nil {
		t.Error("the gateway check without an identity was accepted")
	}
	h := newTestHandler(t, &reg, func(o *HandlerOptions) {
		o.RequireGatewaySVID = true
		o.GatewaySPIFFEID = DefaultGatewaySPIFFEID
	})
	plain := brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")
	if code, _ := serve(h, plain); code != http.StatusForbidden {
		t.Errorf("no TLS with the flag on: %d, want 403", code)
	}
	wrong := brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")
	other := certWithURIs(t, "spiffe://cluster.local/ns/ate-system/sa/atenet-router")
	wrong.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{other}}}
	if code, _ := serve(h, wrong); code != http.StatusForbidden {
		t.Errorf("another workload's certificate: %d, want 403", code)
	}
	if w.pushes.Load() != 0 {
		t.Fatalf("the writer was reached without the gateway SVID")
	}
	good := brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")
	gw := certWithURIs(t, DefaultGatewaySPIFFEID)
	good.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{gw}}}
	if code, resp := serve(h, good); code != http.StatusOK {
		t.Errorf("the gateway's certificate: %d %+v", code, resp)
	}
}

func TestHandlerWriterOutcomes(t *testing.T) {
	var reg Registry
	w := &fakeWriter{err: errors.Join(ErrWriteRefused, errors.New("secret-shaped content"))}
	release, _ := reg.Register(testKick(w))
	defer release()
	h := newTestHandler(t, &reg, nil)
	// A Writer's raw error never reaches the actor: it may carry git or API
	// output produced with hive's credentials.
	if code, resp := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")); code != http.StatusUnprocessableEntity || resp.OK || resp.Error != GenericRefusal || strings.Contains(resp.Error, "secret-shaped") {
		t.Errorf("refused write: %d %+v", code, resp)
	}
	w.err = Refusal("the outgoing diff touches a protected path", errors.New("https://x-access-token:ghs_abc@github.com/o/r.git rejected"))
	if code, resp := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")); code != http.StatusUnprocessableEntity || resp.Error != "the outgoing diff touches a protected path" {
		t.Errorf("public refusal: %d %+v", code, resp)
	}
	w.err = errors.Join(ErrWriteRefused, errors.New("secret-shaped content"))
	if code, _ := serve(h, brokerRequest(http.MethodPost, PullsPath, testRepo, testBranch, goodToken, `{"title":"t"}`)); code != http.StatusUnprocessableEntity {
		t.Errorf("refused PR: %d", code)
	}
	w.err = nil
	if code, _ := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, strings.Repeat("x", 2048))); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized bundle: %d, want 413", code)
	}
	if code, _ := serve(h, brokerRequest(http.MethodPost, PullsPath, testRepo, testBranch, goodToken, `{"title":"t","head":"main"}`)); code != http.StatusBadRequest {
		t.Errorf("a PR body naming its own head: %d, want 400", code)
	}
}

// release cancels a write in flight and waits for it to return, so an actor
// cannot hold its kick open by stalling, and the kick never ends (and hive
// never pulls the workspace back) under a write.
func TestRegistryReleaseCancelsAndWaitsForWritesInFlight(t *testing.T) {
	var reg Registry
	w := &fakeWriter{block: make(chan struct{}), started: make(chan struct{}), sawCancel: make(chan struct{}), proceed: make(chan struct{})}
	release, _ := reg.Register(testKick(w))
	h := newTestHandler(t, &reg, nil)
	done := make(chan int)
	go func() {
		code, _ := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x"))
		done <- code
	}()
	<-w.started
	released := make(chan struct{})
	go func() {
		release()
		close(released)
	}()
	// release cancels the write; the write is still unwinding, so release
	// cannot have returned.
	<-w.sawCancel
	select {
	case <-released:
		t.Fatal("release returned before the cancelled write unwound")
	default:
	}
	close(w.proceed)
	<-released
	if !w.unwound.Load() {
		t.Fatal("release returned before the cancelled write unwound")
	}
	if code := <-done; code == http.StatusOK {
		t.Errorf("a write cancelled by release answered %d", code)
	}
	if reg.Live() != 0 {
		t.Errorf("Live() = %d after release", reg.Live())
	}
}

// The write timeout bounds a stalled write even while the kick is live.
func TestHandlerWriteTimeout(t *testing.T) {
	var reg Registry
	w := &fakeWriter{block: make(chan struct{})}
	release, _ := reg.Register(testKick(w))
	defer release()
	h := newTestHandler(t, &reg, func(o *HandlerOptions) { o.WriteTimeout = 10 * time.Millisecond })
	if code, _ := serve(h, brokerRequest(http.MethodPost, PushPath, testRepo, testBranch, goodToken, "x")); code == http.StatusOK || !w.unwound.Load() {
		t.Errorf("stalled write: %d, unwound %v", code, w.unwound.Load())
	}
}

func TestRegistryRegisterValidates(t *testing.T) {
	var reg Registry
	w := &fakeWriter{}
	for name, mut := range map[string]func(*Kick){
		"no atespace": func(k *Kick) { k.Atespace = "" },
		"no name":     func(k *Kick) { k.Name = "" },
		"no uid":      func(k *Kick) { k.UID = " " },
		"no repo":     func(k *Kick) { k.Repo = "" },
		"bare repo":   func(k *Kick) { k.Repo = "widgets" },
		"no branch":   func(k *Kick) { k.Branch = "" },
		"no writer":   func(k *Kick) { k.Writer = nil },
		"slash name":  func(k *Kick) { k.Name = "a/b" },
	} {
		k := testKick(w)
		mut(&k)
		if _, err := reg.Register(k); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	release, err := reg.Register(testKick(w))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(testKick(w)); err == nil {
		t.Error("a second kick for the same actor was registered")
	}
	release()
	if _, err := reg.Register(testKick(w)); err != nil {
		t.Errorf("re-register after release: %v", err)
	}
	if _, err := NewHandler(HandlerOptions{Registry: &reg}); err == nil {
		t.Error("a handler without a verifier was built")
	}
}
