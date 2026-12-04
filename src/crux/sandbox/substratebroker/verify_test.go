package substratebroker

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testAudience = "https://hive.example.test/substrate-broker/hive-a"
	testAtespace = "hive"
	testActor    = "hive-kick-coder-1"
	testUID      = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"
	testKidEC    = "ec-key-1"
	testKidRSA   = "rsa-key-1"
	testRSABits  = 2048
	testLifetime = 10 * time.Minute
)

var testNow = time.Unix(1_800_000_000, 0)

// testIssuer is an ate-idp-server stand-in: a TLS server publishing a
// discovery document and a key set, with knobs for the failure cases.
type testIssuer struct {
	srv      *httptest.Server
	ec       *ecdsa.PrivateKey
	rsa      *rsa.PrivateKey
	keys     atomic.Value // []map[string]string
	docIss   atomic.Value // string; "" means the server's own URL
	jwksURI  atomic.Value // string; "" means the server's own /jwks
	fetches  atomic.Int32
	redirect atomic.Bool
	// redirectTo is a working discovery document of another issuer: a
	// verifier that followed the redirect would fail with ErrIssuer, not
	// ErrKeyFetch.
	redirectTo atomic.Value // string
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	ti := &testIssuer{}
	var err error
	if ti.ec, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	if ti.rsa, err = rsa.GenerateKey(rand.Reader, testRSABits); err != nil {
		t.Fatal(err)
	}
	ti.keys.Store([]map[string]string{ecJWK(testKidEC, &ti.ec.PublicKey), rsaJWK(testKidRSA, &ti.rsa.PublicKey)})
	ti.docIss.Store("")
	ti.jwksURI.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+discoveryPath, func(w http.ResponseWriter, r *http.Request) {
		if ti.redirect.Load() {
			target, _ := ti.redirectTo.Load().(string)
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		iss, _ := ti.docIss.Load().(string)
		if iss == "" {
			iss = ti.srv.URL
		}
		uri, _ := ti.jwksURI.Load().(string)
		if uri == "" {
			uri = ti.srv.URL + "/openid/v1/jwks"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": iss, "jwks_uri": uri})
	})
	mux.HandleFunc("GET /openid/v1/jwks", func(w http.ResponseWriter, r *http.Request) {
		ti.fetches.Add(1)
		keys, _ := ti.keys.Load().([]map[string]string)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	ti.srv = httptest.NewTLSServer(mux)
	t.Cleanup(ti.srv.Close)
	return ti
}

func (ti *testIssuer) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ti.srv.Certificate())
	return p
}

func (ti *testIssuer) verifier(t *testing.T, mut func(*VerifierOptions)) *Verifier {
	t.Helper()
	opts := VerifierOptions{
		Issuer:    ti.srv.URL,
		Audience:  testAudience,
		Atespaces: []string{testAtespace},
		RootCAs:   ti.pool(),
		Now:       func() time.Time { return testNow },
	}
	if mut != nil {
		mut(&opts)
	}
	v, err := NewVerifier(opts)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ecJWK(kid string, pub *ecdsa.PublicKey) map[string]string {
	b := pub.X.FillBytes(make([]byte, es256CoordLen))
	c := pub.Y.FillBytes(make([]byte, es256CoordLen))
	return map[string]string{"kty": "EC", "kid": kid, "use": "sig", "alg": algES256, "crv": "P-256",
		"x": base64.RawURLEncoding.EncodeToString(b), "y": base64.RawURLEncoding.EncodeToString(c)}
}

func rsaJWK(kid string, pub *rsa.PublicKey) map[string]string {
	return map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "alg": algRS256,
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())}
}

// claims returns a valid claim set for the test actor as minted by
// ate-api-server: aud as an array, nbf five minutes before iat.
func (ti *testIssuer) claims() map[string]any {
	return map[string]any{
		"iss": ti.srv.URL,
		"sub": ActorSubjectPrefix + testAtespace + "/" + testActor,
		"aud": []string{testAudience},
		"iat": testNow.Unix(),
		"nbf": testNow.Add(-5 * time.Minute).Unix(),
		"exp": testNow.Add(testLifetime).Unix(),
		"jti": "test-jti",
		actorClaim: map[string]string{
			"atespace": testAtespace, "actorName": testActor, "actorUID": testUID,
		},
	}
}

func signToken(t *testing.T, header, claims map[string]any, key crypto.Signer) string {
	t.Helper()
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, k, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		sig = append(r.FillBytes(make([]byte, es256CoordLen)), s.FillBytes(make([]byte, es256CoordLen))...)
	case *rsa.PrivateKey:
		var err error
		if sig, err = rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (ti *testIssuer) es256(t *testing.T, claims map[string]any) string {
	return signToken(t, map[string]any{"typ": "JWT", "alg": algES256, "kid": testKidEC}, claims, ti.ec)
}

func TestVerifyAcceptsActorTokens(t *testing.T) {
	ti := newTestIssuer(t)
	v := ti.verifier(t, nil)
	for name, tok := range map[string]string{
		"ES256": ti.es256(t, ti.claims()),
		"RS256": signToken(t, map[string]any{"typ": "JWT", "alg": algRS256, "kid": testKidRSA}, ti.claims(), ti.rsa),
	} {
		id, err := v.Verify(context.Background(), tok)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if id.Atespace != testAtespace || id.Name != testActor || id.UID != testUID || !id.Expiry.Equal(testNow.Add(testLifetime)) {
			t.Errorf("%s: identity = %+v", name, id)
		}
	}
	c := ti.claims()
	c["aud"] = testAudience
	if _, err := v.Verify(context.Background(), ti.es256(t, c)); err != nil {
		t.Errorf("a string aud naming this hive: %v", err)
	}
}

// Every way a token can be wrong is refused, with the matching sentinel.
func TestVerifyRefuses(t *testing.T) {
	ti := newTestIssuer(t)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mutate := func(f func(map[string]any)) string {
		c := ti.claims()
		f(c)
		return ti.es256(t, c)
	}
	cases := []struct {
		name  string
		token string
		want  error
	}{
		{"empty", "", ErrNoToken},
		{"not a JWS", "abc.def", ErrMalformed},
		{"oversized", strings.Repeat("a", maxTokenBytes+1), ErrMalformed},
		{"alg none", signToken(t, map[string]any{"alg": "none", "kid": testKidEC}, ti.claims(), ti.ec), ErrAlgorithm},
		{"alg HS256", signToken(t, map[string]any{"alg": "HS256", "kid": testKidEC}, ti.claims(), ti.ec), ErrAlgorithm},
		{"RS256 header on the EC key", signToken(t, map[string]any{"alg": algRS256, "kid": testKidEC}, ti.claims(), ti.rsa), ErrAlgorithm},
		{"no kid", signToken(t, map[string]any{"alg": algES256}, ti.claims(), ti.ec), ErrMalformed},
		{"crit header", signToken(t, map[string]any{"alg": algES256, "kid": testKidEC, "crit": []string{"x"}}, ti.claims(), ti.ec), ErrMalformed},
		{"wrong typ", signToken(t, map[string]any{"alg": algES256, "kid": testKidEC, "typ": "at+jwt"}, ti.claims(), ti.ec), ErrMalformed},
		{"signed by another key", signToken(t, map[string]any{"alg": algES256, "kid": testKidEC}, ti.claims(), other), ErrSignature},
		{"unknown kid", signToken(t, map[string]any{"alg": algES256, "kid": "nope"}, ti.claims(), ti.ec), ErrUnknownKey},
		{"wrong issuer", mutate(func(c map[string]any) { c["iss"] = "https://idp.elsewhere.test" }), ErrIssuer},
		{"no issuer", mutate(func(c map[string]any) { delete(c, "iss") }), ErrIssuer},
		{"another atespace", mutate(func(c map[string]any) {
			c["sub"] = "actor/elsewhere/" + testActor
			c[actorClaim] = map[string]string{"atespace": "elsewhere", "actorName": testActor, "actorUID": testUID}
		}), ErrSubject},
		{"name that is not a DNS label", mutate(func(c map[string]any) {
			c["sub"] = "actor/" + testAtespace + "/Hive_Kick"
			c[actorClaim] = map[string]string{"atespace": testAtespace, "actorName": "Hive_Kick", "actorUID": testUID}
		}), ErrSubject},
		{"quoted exp", mutate(func(c map[string]any) { c["exp"] = "1800000600" }), ErrMalformed},
		{"fractional exp", mutate(func(c map[string]any) { c["exp"] = 1800000600.5 }), ErrMalformed},
		{"huge exp", mutate(func(c map[string]any) { c["exp"] = int64(1) << 62 }), ErrMalformed},
		{"wrong audience", mutate(func(c map[string]any) { c["aud"] = []string{"https://other-hive.test"} }), ErrAudience},
		{"no audience", mutate(func(c map[string]any) { delete(c, "aud") }), ErrAudience},
		{"worker-for-actor subject", mutate(func(c map[string]any) {
			c["sub"] = "worker-for-actor/" + testAtespace + "/" + testActor
		}), ErrSubject},
		{"worker-for-actor claim", mutate(func(c map[string]any) {
			c[workerForActorClaim] = map[string]string{"atespace": testAtespace}
		}), ErrSubject},
		{"subject without a name", mutate(func(c map[string]any) { c["sub"] = "actor/" + testAtespace }), ErrSubject},
		{"subject with extra segments", mutate(func(c map[string]any) { c["sub"] = "actor/a/b/c" }), ErrSubject},
		{"actor claim disagrees with sub", mutate(func(c map[string]any) {
			c[actorClaim] = map[string]string{"atespace": testAtespace, "actorName": "someone-else", "actorUID": testUID}
		}), ErrSubject},
		{"no actor UID", mutate(func(c map[string]any) {
			c[actorClaim] = map[string]string{"atespace": testAtespace, "actorName": testActor}
		}), ErrSubject},
		{"no actor claim", mutate(func(c map[string]any) { delete(c, actorClaim) }), ErrSubject},
		{"expired", mutate(func(c map[string]any) {
			c["iat"] = testNow.Add(-testLifetime - DefaultClockSkew).Unix()
			c["exp"] = testNow.Add(-DefaultClockSkew).Unix()
		}), ErrExpired},
		{"no exp", mutate(func(c map[string]any) { delete(c, "exp") }), ErrMalformed},
		{"no iat", mutate(func(c map[string]any) { delete(c, "iat") }), ErrMalformed},
		{"iat in the future", mutate(func(c map[string]any) {
			c["iat"] = testNow.Add(time.Minute).Unix()
			c["exp"] = testNow.Add(time.Minute + testLifetime).Unix()
		}), ErrNotYetValid},
		{"nbf in the future", mutate(func(c map[string]any) { c["nbf"] = testNow.Add(time.Minute).Unix() }), ErrNotYetValid},
		{"bad nbf", mutate(func(c map[string]any) { c["nbf"] = "soon" }), ErrMalformed},
		{"lifetime too long", mutate(func(c map[string]any) { c["exp"] = testNow.Add(time.Hour).Unix() }), ErrLifetime},
		{"exp before iat", mutate(func(c map[string]any) {
			c["exp"] = testNow.Add(time.Second).Unix()
			c["iat"] = testNow.Add(2 * time.Second).Unix()
		}), ErrLifetime},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh verifier per case, so the unknown-kid rate limit of
			// one case cannot mask another.
			v := ti.verifier(t, nil)
			_, err := v.Verify(context.Background(), tc.token)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestVerifyClockSkewIsBounded(t *testing.T) {
	ti := newTestIssuer(t)
	v := ti.verifier(t, nil)
	c := ti.claims()
	c["iat"] = testNow.Add(-testLifetime).Unix()
	c["exp"] = testNow.Add(-DefaultClockSkew / 2).Unix()
	if _, err := v.Verify(context.Background(), ti.es256(t, c)); err != nil {
		t.Errorf("a token expired by less than the skew: %v", err)
	}
	for _, skew := range []time.Duration{-time.Second, MaxClockSkew + time.Second} {
		if _, err := NewVerifier(VerifierOptions{Issuer: ti.srv.URL, Audience: testAudience, Atespaces: []string{testAtespace}, RootCAs: ti.pool(), ClockSkew: skew}); !errors.Is(err, ErrVerifierSetup) {
			t.Errorf("skew %s: err = %v, want ErrVerifierSetup", skew, err)
		}
	}
	for _, life := range []time.Duration{-time.Second, MaxLifetimeCeiling + time.Second} {
		if _, err := NewVerifier(VerifierOptions{Issuer: ti.srv.URL, Audience: testAudience, Atespaces: []string{testAtespace}, RootCAs: ti.pool(), MaxLifetime: life}); !errors.Is(err, ErrVerifierSetup) {
			t.Errorf("lifetime %s: err = %v, want ErrVerifierSetup", life, err)
		}
	}
}

// The issuer is only trusted through the pinned bundle, its discovery
// document must name the pinned issuer, the key set must live on the
// issuer's host, and redirects are not followed.
func TestVerifyKeyFetchIsPinned(t *testing.T) {
	ti := newTestIssuer(t)
	elsewhere := newTestIssuer(t)
	tok := ti.es256(t, ti.claims())

	// httptest servers share one certificate, so "another CA" is an empty
	// bundle here.
	v := ti.verifier(t, func(o *VerifierOptions) { o.RootCAs = x509.NewCertPool() })
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrKeyFetch) {
		t.Errorf("issuer certificate outside the bundle: err = %v, want ErrKeyFetch", err)
	}
	// The configured bundle is the transport's whole trust: Go consults the
	// system roots only when RootCAs is nil.
	pinned := ti.pool()
	v = ti.verifier(t, func(o *VerifierOptions) { o.RootCAs = pinned })
	if tr, ok := v.client.Transport.(*http.Transport); !ok || tr.TLSClientConfig.RootCAs != pinned || tr.Proxy != nil {
		t.Error("the key fetch transport does not trust exactly the configured bundle, directly")
	}

	ti.docIss.Store("https://idp.elsewhere.test")
	if _, err := ti.verifier(t, nil).Verify(context.Background(), tok); !errors.Is(err, ErrIssuer) {
		t.Errorf("discovery names another issuer: err = %v, want ErrIssuer", err)
	}
	ti.docIss.Store("")

	ti.jwksURI.Store(elsewhere.srv.URL + "/openid/v1/jwks")
	if _, err := ti.verifier(t, nil).Verify(context.Background(), tok); !errors.Is(err, ErrKeyFetch) {
		t.Errorf("jwks_uri on another host: err = %v, want ErrKeyFetch", err)
	}
	ti.jwksURI.Store("http://" + strings.TrimPrefix(ti.srv.URL, "https://") + "/openid/v1/jwks")
	if _, err := ti.verifier(t, nil).Verify(context.Background(), tok); !errors.Is(err, ErrKeyFetch) || !strings.Contains(err.Error(), "jwks_uri") {
		t.Errorf("plain-HTTP jwks_uri: err = %v, want the jwks_uri refusal", err)
	}
	ti.jwksURI.Store("")

	ti.redirectTo.Store(elsewhere.srv.URL + discoveryPath)
	ti.redirect.Store(true)
	if _, err := ti.verifier(t, nil).Verify(context.Background(), tok); !errors.Is(err, ErrKeyFetch) {
		t.Errorf("redirected discovery: err = %v, want ErrKeyFetch", err)
	}
	ti.redirect.Store(false)

	ti.keys.Store([]map[string]string{{"kty": "oct", "kid": "k", "k": "c2VjcmV0"}})
	if _, err := ti.verifier(t, nil).Verify(context.Background(), tok); !errors.Is(err, ErrKeyFetch) {
		t.Errorf("a key set with only a symmetric key: err = %v, want ErrKeyFetch", err)
	}
}

// An unknown kid refetches the key set at most once per refresh interval,
// and a rotated-in key is picked up after it.
func TestVerifyUnknownKidRefetchIsRateLimited(t *testing.T) {
	ti := newTestIssuer(t)
	now := testNow
	v := ti.verifier(t, func(o *VerifierOptions) { o.Now = func() time.Time { return now } })
	if _, err := v.Verify(context.Background(), ti.es256(t, ti.claims())); err != nil {
		t.Fatal(err)
	}
	rotated, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ti.keys.Store([]map[string]string{ecJWK(testKidEC, &ti.ec.PublicKey), ecJWK("ec-key-2", &rotated.PublicKey)})
	newTok := signToken(t, map[string]any{"alg": algES256, "kid": "ec-key-2"}, ti.claims(), rotated)
	if _, err := v.Verify(context.Background(), newTok); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("inside the refresh interval: err = %v, want ErrUnknownKey", err)
	}
	for i := 0; i < 5; i++ {
		_, _ = v.Verify(context.Background(), newTok)
	}
	if got := ti.fetches.Load(); got != 1 {
		t.Errorf("key set fetched %d times inside the interval, want 1", got)
	}
	now = now.Add(DefaultKeyRefreshInterval)
	if _, err := v.Verify(context.Background(), newTok); err != nil {
		t.Errorf("after the interval the rotated key verifies: %v", err)
	}
}

func TestNewVerifierRequiresPinnedSettings(t *testing.T) {
	pool := x509.NewCertPool()
	for name, opts := range map[string]VerifierOptions{
		"no issuer":   {Audience: testAudience, Atespaces: []string{testAtespace}, RootCAs: pool},
		"no audience": {Issuer: "https://idp.ate-system.svc", Atespaces: []string{testAtespace}, RootCAs: pool},
		"no bundle":   {Issuer: "https://idp.ate-system.svc", Audience: testAudience, Atespaces: []string{testAtespace}},
		"no atespace": {Issuer: "https://idp.ate-system.svc", Audience: testAudience, Atespaces: []string{" "}, RootCAs: pool},
	} {
		if _, err := NewVerifier(opts); !errors.Is(err, ErrVerifierSetup) {
			t.Errorf("%s: err = %v, want ErrVerifierSetup", name, err)
		}
	}
	var nilV *Verifier
	if _, err := nilV.Verify(context.Background(), "a.b.c"); !errors.Is(err, ErrVerifierSetup) {
		t.Errorf("nil verifier: err = %v", err)
	}
}

func TestParseIssuer(t *testing.T) {
	good := map[string]string{
		"https://idp.ate-system.svc":             "idp.ate-system.svc",
		"https://cluster-a.idp.example.com:8443": "cluster-a.idp.example.com:8443",
	}
	for in, want := range good {
		if got, err := ParseIssuer(in); err != nil || got != want {
			t.Errorf("ParseIssuer(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{
		"", "idp.ate-system.svc", "http://idp.ate-system.svc", "https://idp.ate-system.svc/",
		"https://idp.ate-system.svc/path", "https://u:p@idp.ate-system.svc", "https://idp.ate-system.svc?x=1",
		"https://idp.ate-system.svc#f", "https://",
	} {
		if _, err := ParseIssuer(in); !errors.Is(err, ErrVerifierSetup) {
			t.Errorf("ParseIssuer(%q) accepted", in)
		}
	}
}

func TestBearerToken(t *testing.T) {
	req := func(values ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		for _, v := range values {
			r.Header.Add("Authorization", v)
		}
		return r
	}
	if tok, err := BearerToken(req("Bearer abc.def.ghi")); err != nil || tok != "abc.def.ghi" {
		t.Errorf("Bearer: %q, %v", tok, err)
	}
	if tok, err := BearerToken(req("bearer abc")); err != nil || tok != "abc" {
		t.Errorf("lowercase scheme: %q, %v", tok, err)
	}
	for name, r := range map[string]*http.Request{
		"none":        req(),
		"two headers": req("Bearer a", "Bearer b"),
		"basic":       req("Basic dXNlcjpwYXNz"),
		"placeholder": req("placeholder"),
		"empty token": req("Bearer  "),
	} {
		if _, err := BearerToken(r); !errors.Is(err, ErrNoToken) {
			t.Errorf("%s: err = %v, want ErrNoToken", name, err)
		}
	}
}

func TestParseJWKRefusesWeakOrForeignKeys(t *testing.T) {
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	offCurve := ecJWK("k", &p256.PublicKey)
	offCurve["y"] = offCurve["x"]
	wrongAlg := ecJWK("k", &p256.PublicKey)
	wrongAlg["alg"] = "ES384"
	cases := map[string]map[string]string{
		"1024-bit RSA":  rsaJWK("k", &small.PublicKey),
		"P-384":         {"kty": "EC", "kid": "k", "crv": "P-384", "x": base64.RawURLEncoding.EncodeToString(p384.X.Bytes()), "y": base64.RawURLEncoding.EncodeToString(p384.Y.Bytes())},
		"off the curve": offCurve,
		"EC with ES384": wrongAlg,
		"oct":           {"kty": "oct", "k": "c2VjcmV0"},
	}
	for name, m := range cases {
		raw, _ := json.Marshal(m)
		var k jwk
		_ = json.Unmarshal(raw, &k)
		if _, err := parseJWK(k); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// A key removed from the issuer's set stops verifying once the cached set
// passes its max age, even though its kid is known: removal is Substrate's
// only revocation.
func TestVerifyRemovedKeyStopsAfterMaxAge(t *testing.T) {
	ti := newTestIssuer(t)
	now := testNow
	v := ti.verifier(t, func(o *VerifierOptions) { o.Now = func() time.Time { return now } })
	tok := ti.es256(t, ti.claims())
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	ti.keys.Store([]map[string]string{rsaJWK(testKidRSA, &ti.rsa.PublicKey)})
	now = now.Add(DefaultKeyMaxAge)
	// Keep the token itself inside its validity window.
	c := ti.claims()
	c["iat"], c["exp"] = now.Unix(), now.Add(testLifetime).Unix()
	if _, err := v.Verify(context.Background(), ti.es256(t, c)); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("a removed key after the max age: err = %v, want ErrUnknownKey", err)
	}
}

// A requester that cancels its request cannot spend the refresh window: the
// fetch runs on a context it does not control, so the keys load anyway.
func TestVerifyCancelledRequestStillLoadsKeys(t *testing.T) {
	ti := newTestIssuer(t)
	v := ti.verifier(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	junk := signToken(t, map[string]any{"alg": algES256, "kid": "unknown"}, ti.claims(), ti.ec)
	if _, err := v.Verify(ctx, junk); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("junk kid: err = %v, want ErrUnknownKey", err)
	}
	if _, err := v.Verify(context.Background(), ti.es256(t, ti.claims())); err != nil {
		t.Errorf("a valid token right after a cancelled fetch: %v", err)
	}
}
