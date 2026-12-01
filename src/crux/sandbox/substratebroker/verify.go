// Package substratebroker is hive's side of Substrate phase 3
// (hivecommons/hive#17933, ADR-0026): a broker endpoint a Substrate actor
// reaches through atenet-egress, which injects an actor JWT into the request.
// The broker verifies that token, matches it to the kick hive is running in
// that actor, and does the GitHub write itself. The actor never holds a
// credential, and no token leaves hive.
//
// This file is the token check. It follows Substrate's guides/actor-jwts.md:
// the issuer is pinned, its discovery document and key set are fetched over
// TLS that chains only to the ClusterTrustBundle the operator projects, the
// audience is the one this hive put in the actor's EgressPolicy, the subject
// must be actor/<atespace>/<name> (a worker-for-actor token is refused), and
// the token must be short-lived and inside its validity window with a
// bounded clock skew. Every failure is an error; nothing is accepted by
// default.
package substratebroker

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxLifetime bounds exp minus iat. Substrate mints tokens of 300
	// to 3600 seconds; hive asks for SubstrateBrokerTokenLifetime and refuses
	// anything longer than this.
	DefaultMaxLifetime = 15 * time.Minute
	// MaxLifetimeCeiling is the longest lifetime an operator may allow:
	// Substrate's own maximum.
	MaxLifetimeCeiling = time.Hour
	// DefaultClockSkew is the leeway on exp, nbf and iat.
	DefaultClockSkew = 30 * time.Second
	// MaxClockSkew caps the configured leeway, so a typo cannot turn an
	// expired token into a valid one for long.
	MaxClockSkew = 2 * time.Minute
	// DefaultKeyRefreshInterval is the least time between two key set
	// fetches triggered by an unknown kid, so invalid tokens cannot hammer
	// ate-idp-server (actor-jwts.md asks relying parties to rate-limit).
	DefaultKeyRefreshInterval = 30 * time.Second
	// DefaultKeyMaxAge is how long a fetched key set is trusted before it is
	// fetched again even for a known kid. Removing a key from the pool is
	// Substrate's only revocation, and it takes effect only when relying
	// parties refetch.
	DefaultKeyMaxAge = 5 * time.Minute

	fetchTimeout      = 10 * time.Second
	maxDocumentBytes  = 1 << 20
	maxTokenBytes     = 8 << 10
	minRSAKeyBits     = 2048
	es256SignatureLen = 64
	es256CoordLen     = 32
	discoveryPath     = "/.well-known/openid-configuration"
	// maxNumericDate bounds exp, iat and nbf (about the year 36812), so no
	// value can overflow time arithmetic.
	maxNumericDate = int64(1) << 40
	// maxDNSLabel is the longest atespace or actor name Substrate allows.
	maxDNSLabel = 63

	algES256 = "ES256"
	algRS256 = "RS256"

	// ActorSubjectPrefix is the only subject kind the broker accepts.
	ActorSubjectPrefix = "actor/"
	// workerForActorClaim marks a token a worker mints on an actor's behalf;
	// the broker wants the actor itself and refuses it outright.
	workerForActorClaim = "worker-for-actor.ate.dev"
	actorClaim          = "actor.ate.dev"
)

// Sentinel errors, one per refusal class, so callers and tests can tell them
// apart. Every one of them means "refuse the request".
var (
	ErrNoToken       = errors.New("substrate broker: no actor JWT on the request")
	ErrMalformed     = errors.New("substrate broker: malformed actor JWT")
	ErrAlgorithm     = errors.New("substrate broker: actor JWT algorithm not accepted")
	ErrUnknownKey    = errors.New("substrate broker: actor JWT signed by an unknown key")
	ErrSignature     = errors.New("substrate broker: actor JWT signature does not verify")
	ErrIssuer        = errors.New("substrate broker: actor JWT issuer is not the pinned issuer")
	ErrAudience      = errors.New("substrate broker: actor JWT audience is not this hive's")
	ErrSubject       = errors.New("substrate broker: actor JWT subject is not an actor")
	ErrExpired       = errors.New("substrate broker: actor JWT has expired")
	ErrNotYetValid   = errors.New("substrate broker: actor JWT is not valid yet")
	ErrLifetime      = errors.New("substrate broker: actor JWT lifetime is too long")
	ErrKeyFetch      = errors.New("substrate broker: cannot fetch the issuer's keys")
	ErrVerifierSetup = errors.New("substrate broker: verifier is not configured")
)

// Identity is the actor a verified token names.
type Identity struct {
	Atespace string
	Name     string
	UID      string
	Expiry   time.Time
}

// VerifierOptions configure a Verifier. Issuer, Audience and RootCAs are
// required.
type VerifierOptions struct {
	// Issuer is the pinned issuer URL, https://host[:port] with no path.
	Issuer string
	// Audience is the one audience this hive accepts.
	Audience string
	// Atespaces are the atespaces this hive creates actors in. A token for an
	// actor in any other atespace is refused: an editor of another atespace
	// on the same install can write an EgressPolicy that requests this
	// hive's audience for their own actors. At least one is required.
	Atespaces []string
	// RootCAs is the only trust the issuer's TLS certificate may chain to:
	// the servicedns ClusterTrustBundle projection. System roots are not
	// added.
	RootCAs *x509.CertPool
	// MaxLifetime bounds exp-iat; zero is DefaultMaxLifetime, and it may not
	// exceed MaxLifetimeCeiling.
	MaxLifetime time.Duration
	// ClockSkew is the leeway on time claims; zero is DefaultClockSkew, and
	// it may not exceed MaxClockSkew.
	ClockSkew time.Duration
	// KeyRefreshInterval is the least time between unknown-kid refetches;
	// zero is DefaultKeyRefreshInterval.
	KeyRefreshInterval time.Duration
	// KeyMaxAge is how long a fetched key set is used before it is fetched
	// again; zero is DefaultKeyMaxAge.
	KeyMaxAge time.Duration
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Verifier checks actor JWTs against one pinned issuer. It is safe for
// concurrent use.
type Verifier struct {
	issuer   string
	host     string
	audience string
	maxLife  time.Duration
	skew     time.Duration
	refresh  time.Duration
	maxAge   time.Duration
	spaces   map[string]bool
	now      func() time.Time
	client   *http.Client

	// fetchMu serialises key set fetches; it is never held by a
	// verification that finds its key in a fresh cache.
	fetchMu sync.Mutex
	// mu guards the fields below and is never held across network I/O.
	mu          sync.RWMutex
	keys        map[string]verifyKey
	lastAttempt time.Time
	lastSuccess time.Time
}

type verifyKey struct {
	alg string
	pub crypto.PublicKey
}

// NewVerifier validates opts and returns a Verifier. It does not contact the
// issuer; keys are fetched on first use.
func NewVerifier(opts VerifierOptions) (*Verifier, error) {
	host, err := ParseIssuer(opts.Issuer)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Audience) == "" {
		return nil, fmt.Errorf("%w: an audience is required", ErrVerifierSetup)
	}
	if opts.RootCAs == nil {
		return nil, fmt.Errorf("%w: the issuer's trust bundle is required (system roots are never used)", ErrVerifierSetup)
	}
	spaces := map[string]bool{}
	for _, a := range opts.Atespaces {
		if a = strings.TrimSpace(a); a != "" {
			spaces[a] = true
		}
	}
	if len(spaces) == 0 {
		return nil, fmt.Errorf("%w: at least one atespace is required", ErrVerifierSetup)
	}
	v := &Verifier{
		issuer:   opts.Issuer,
		host:     host,
		audience: opts.Audience,
		maxLife:  opts.MaxLifetime,
		skew:     opts.ClockSkew,
		refresh:  opts.KeyRefreshInterval,
		maxAge:   opts.KeyMaxAge,
		spaces:   spaces,
		now:      opts.Now,
		keys:     map[string]verifyKey{},
	}
	if v.maxLife == 0 {
		v.maxLife = DefaultMaxLifetime
	}
	if v.maxLife < 0 || v.maxLife > MaxLifetimeCeiling {
		return nil, fmt.Errorf("%w: max lifetime %s is outside (0, %s]", ErrVerifierSetup, v.maxLife, MaxLifetimeCeiling)
	}
	if v.skew == 0 {
		v.skew = DefaultClockSkew
	}
	if v.skew < 0 || v.skew > MaxClockSkew {
		return nil, fmt.Errorf("%w: clock skew %s is outside (0, %s]", ErrVerifierSetup, v.skew, MaxClockSkew)
	}
	if v.refresh <= 0 {
		v.refresh = DefaultKeyRefreshInterval
	}
	if v.maxAge <= 0 {
		v.maxAge = DefaultKeyMaxAge
	}
	if v.now == nil {
		v.now = time.Now
	}
	v.client = &http.Client{
		Timeout: fetchTimeout,
		Transport: &http.Transport{
			// Proxy is left unset, so the issuer is reached directly, and its
			// certificate must chain to the ClusterTrustBundle and nothing else.
			TLSClientConfig: &tls.Config{RootCAs: opts.RootCAs, MinVersion: tls.VersionTLS12},
		},
		// A redirect could send the key fetch to a host the issuer does not
		// name; follow none.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return v, nil
}

// ParseIssuer checks that raw is https://host[:port] with no userinfo, path,
// query or fragment (Substrate's issuer shape) and returns its host.
func ParseIssuer(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("%w: issuer %q must be https://host[:port] with no path, query or fragment", ErrVerifierSetup, raw)
	}
	return u.Host, nil
}

// BearerToken returns the token from the request's single Authorization:
// Bearer header. atenet-egress replaces the header's value, so a request
// without one, or with two, carries no token the broker can trust.
func BearerToken(r *http.Request) (string, error) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", ErrNoToken
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", ErrNoToken
	}
	return strings.TrimSpace(token), nil
}

type jwtHeader struct {
	Alg  string          `json:"alg"`
	Kid  string          `json:"kid"`
	Typ  string          `json:"typ"`
	Crit json.RawMessage `json:"crit"`
}

type actorClaims struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actorName"`
	ActorUID  string `json:"actorUID"`
}

// Verify checks raw and returns the actor it names, or an error wrapping one
// of the sentinel errors above.
func (v *Verifier) Verify(ctx context.Context, raw string) (Identity, error) {
	if v == nil {
		return Identity{}, ErrVerifierSetup
	}
	if raw == "" {
		return Identity{}, ErrNoToken
	}
	if len(raw) > maxTokenBytes {
		return Identity{}, fmt.Errorf("%w: token is longer than %d bytes", ErrMalformed, maxTokenBytes)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Identity{}, fmt.Errorf("%w: not a compact JWS", ErrMalformed)
	}
	var hdr jwtHeader
	if err := decodeSegment(parts[0], &hdr); err != nil {
		return Identity{}, fmt.Errorf("%w: header: %v", ErrMalformed, err)
	}
	if hdr.Alg != algES256 && hdr.Alg != algRS256 {
		return Identity{}, fmt.Errorf("%w: %q", ErrAlgorithm, hdr.Alg)
	}
	if hdr.Typ != "" && !strings.EqualFold(hdr.Typ, "JWT") {
		return Identity{}, fmt.Errorf("%w: typ %q", ErrMalformed, hdr.Typ)
	}
	if len(hdr.Crit) > 0 {
		return Identity{}, fmt.Errorf("%w: critical header extensions are not supported", ErrMalformed)
	}
	if hdr.Kid == "" {
		return Identity{}, fmt.Errorf("%w: no kid", ErrMalformed)
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return Identity{}, fmt.Errorf("%w: signature encoding", ErrMalformed)
	}
	key, err := v.key(ctx, hdr.Kid)
	if err != nil {
		return Identity{}, err
	}
	if key.alg != hdr.Alg {
		return Identity{}, fmt.Errorf("%w: key %q is %s, token says %s", ErrAlgorithm, hdr.Kid, key.alg, hdr.Alg)
	}
	if err := verifySignature(key, parts[0]+"."+parts[1], sig); err != nil {
		return Identity{}, err
	}

	// Only now, with the signature good, are the claims worth reading.
	var claims map[string]json.RawMessage
	if err := decodeSegment(parts[1], &claims); err != nil {
		return Identity{}, fmt.Errorf("%w: claims: %v", ErrMalformed, err)
	}
	return v.checkClaims(claims)
}

func (v *Verifier) checkClaims(claims map[string]json.RawMessage) (Identity, error) {
	var iss string
	if err := json.Unmarshal(claims["iss"], &iss); err != nil || iss != v.issuer {
		return Identity{}, fmt.Errorf("%w: iss %q", ErrIssuer, iss)
	}
	if !audienceContains(claims["aud"], v.audience) {
		return Identity{}, ErrAudience
	}
	if _, ok := claims[workerForActorClaim]; ok {
		return Identity{}, fmt.Errorf("%w: a worker-for-actor token is not the actor", ErrSubject)
	}
	var sub string
	if err := json.Unmarshal(claims["sub"], &sub); err != nil || !strings.HasPrefix(sub, ActorSubjectPrefix) {
		return Identity{}, fmt.Errorf("%w: sub %q", ErrSubject, sub)
	}
	segs := strings.Split(strings.TrimPrefix(sub, ActorSubjectPrefix), "/")
	if len(segs) != 2 || !dnsLabel(segs[0]) || !dnsLabel(segs[1]) {
		return Identity{}, fmt.Errorf("%w: sub %q is not actor/<atespace>/<name>", ErrSubject, sub)
	}
	if !v.spaces[segs[0]] {
		return Identity{}, fmt.Errorf("%w: atespace %q is not one this hive creates actors in", ErrSubject, segs[0])
	}
	var actor actorClaims
	if err := json.Unmarshal(claims[actorClaim], &actor); err != nil {
		return Identity{}, fmt.Errorf("%w: no %s claim", ErrSubject, actorClaim)
	}
	if actor.Atespace != segs[0] || actor.ActorName != segs[1] || strings.TrimSpace(actor.ActorUID) == "" {
		return Identity{}, fmt.Errorf("%w: %s does not match sub %q or has no actorUID", ErrSubject, actorClaim, sub)
	}

	now := v.now()
	exp, okExp := numericDate(claims["exp"])
	iat, okIat := numericDate(claims["iat"])
	if !okExp || !okIat {
		return Identity{}, fmt.Errorf("%w: exp and iat are required", ErrMalformed)
	}
	if !now.Before(exp.Add(v.skew)) {
		return Identity{}, fmt.Errorf("%w: exp %s", ErrExpired, exp.UTC().Format(time.RFC3339))
	}
	if iat.After(now.Add(v.skew)) {
		return Identity{}, fmt.Errorf("%w: iat %s is in the future", ErrNotYetValid, iat.UTC().Format(time.RFC3339))
	}
	if raw, ok := claims["nbf"]; ok {
		nbf, okNbf := numericDate(raw)
		if !okNbf {
			return Identity{}, fmt.Errorf("%w: nbf", ErrMalformed)
		}
		if nbf.After(now.Add(v.skew)) {
			return Identity{}, fmt.Errorf("%w: nbf %s", ErrNotYetValid, nbf.UTC().Format(time.RFC3339))
		}
	}
	if life := exp.Sub(iat); life <= 0 || life > v.maxLife {
		return Identity{}, fmt.Errorf("%w: %s, at most %s accepted", ErrLifetime, life, v.maxLife)
	}
	return Identity{Atespace: segs[0], Name: segs[1], UID: actor.ActorUID, Expiry: exp}, nil
}

// audienceContains accepts aud as a string or an array of strings (RFC 7519;
// Substrate always sends an array) and reports whether want is in it.
func audienceContains(raw json.RawMessage, want string) bool {
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		var one string
		if err := json.Unmarshal(raw, &one); err != nil {
			return false
		}
		list = []string{one}
	}
	for _, a := range list {
		if a == want {
			return true
		}
	}
	return false
}

// numericDate reads an unquoted JSON integer of Unix seconds in
// (0, maxNumericDate). Strings, fractions, exponents and out-of-range values
// are refused.
func numericDate(raw json.RawMessage) (time.Time, bool) {
	if len(raw) == 0 || raw[0] < '0' || raw[0] > '9' {
		return time.Time{}, false
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
	}
	var secs int64
	if err := json.Unmarshal(raw, &secs); err != nil || secs <= 0 || secs >= maxNumericDate {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

// b64 is strict base64url without padding: one encoding per byte string, no
// ignored newlines or trailing bits.
var b64 = base64.RawURLEncoding.Strict()

// dnsLabel reports whether s is a lowercase RFC 1123 label, the shape of an
// atespace and an actor name.
func dnsLabel(s string) bool {
	if s == "" || len(s) > maxDNSLabel || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func decodeSegment(seg string, out any) error {
	data, err := b64.DecodeString(seg)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	return dec.Decode(out)
}

func verifySignature(key verifyKey, signingInput string, sig []byte) error {
	digest := sha256.Sum256([]byte(signingInput))
	switch pub := key.pub.(type) {
	case *ecdsa.PublicKey:
		if key.alg != algES256 || len(sig) != es256SignatureLen {
			return ErrSignature
		}
		r := new(big.Int).SetBytes(sig[:es256CoordLen])
		s := new(big.Int).SetBytes(sig[es256CoordLen:])
		if !ecdsa.Verify(pub, digest[:], r, s) {
			return ErrSignature
		}
		return nil
	case *rsa.PublicKey:
		if key.alg != algRS256 {
			return ErrSignature
		}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
			return ErrSignature
		}
		return nil
	}
	return ErrSignature
}

// key returns the key for kid. The key set is fetched the first time, again
// once it is older than the max age, and for an unknown kid at most once per
// refresh interval. Fetches run outside the cache lock and on a context the
// requester cannot cancel, so a dropped connection cannot spend the refresh
// window or block verifications whose key is cached.
func (v *Verifier) key(ctx context.Context, kid string) (verifyKey, error) {
	if k, ok, fresh := v.cached(kid); ok && fresh {
		return k, nil
	}
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	// Another request may have fetched while this one waited.
	k, ok, fresh := v.cached(kid)
	if ok && fresh {
		return k, nil
	}
	v.mu.RLock()
	stale := v.lastSuccess.IsZero() || v.now().Sub(v.lastSuccess) >= v.maxAge
	limited := !v.lastAttempt.IsZero() && v.now().Sub(v.lastAttempt) < v.refresh
	v.mu.RUnlock()
	if limited && !stale {
		return verifyKey{}, fmt.Errorf("%w: %q", ErrUnknownKey, kid)
	}
	if limited && stale {
		// The set is past its max age and the last attempt was recent and
		// failed: refuse rather than trust an old key or hammer the issuer.
		return verifyKey{}, fmt.Errorf("%w: the key set is stale and the issuer was just tried", ErrKeyFetch)
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	v.mu.Lock()
	v.lastAttempt = v.now()
	v.mu.Unlock()
	keys, err := v.fetchKeys(fetchCtx)
	if err != nil {
		if stale {
			// A stale set is not used once its max age has passed.
			v.mu.Lock()
			v.keys = map[string]verifyKey{}
			v.mu.Unlock()
		}
		return verifyKey{}, err
	}
	v.mu.Lock()
	v.keys, v.lastSuccess = keys, v.now()
	v.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return verifyKey{}, fmt.Errorf("%w: %q", ErrUnknownKey, kid)
}

// cached returns the cached key for kid and whether the cache is younger
// than the max age.
func (v *Verifier) cached(kid string) (verifyKey, bool, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	k, ok := v.keys[kid]
	fresh := !v.lastSuccess.IsZero() && v.now().Sub(v.lastSuccess) < v.maxAge
	return k, ok, fresh
}

type discoveryDoc struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// fetchKeys reads the discovery document, checks it names the pinned issuer,
// and reads the key set it points to, which must be on the issuer's own host.
func (v *Verifier) fetchKeys(ctx context.Context) (map[string]verifyKey, error) {
	var doc discoveryDoc
	if err := v.getJSON(ctx, v.issuer+discoveryPath, &doc); err != nil {
		return nil, err
	}
	if doc.Issuer != v.issuer {
		return nil, fmt.Errorf("%w: discovery document names issuer %q", ErrIssuer, doc.Issuer)
	}
	u, err := url.Parse(doc.JWKSURI)
	if err != nil || u.Scheme != "https" || u.Host != v.host || u.User != nil {
		return nil, fmt.Errorf("%w: jwks_uri %q is not https on the issuer's host", ErrKeyFetch, doc.JWKSURI)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := v.getJSON(ctx, u.String(), &set); err != nil {
		return nil, err
	}
	keys := map[string]verifyKey{}
	for _, k := range set.Keys {
		if k.Kid == "" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		parsed, err := parseJWK(k)
		if err != nil {
			continue
		}
		keys[k.Kid] = parsed
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: the key set has no usable ES256 or RS256 key", ErrKeyFetch)
	}
	return keys, nil
}

func parseJWK(k jwk) (verifyKey, error) {
	switch k.Kty {
	case "EC":
		if k.Crv != "P-256" || (k.Alg != "" && k.Alg != algES256) {
			return verifyKey{}, errors.New("unsupported EC key")
		}
		x, errX := b64.DecodeString(k.X)
		y, errY := b64.DecodeString(k.Y)
		if errX != nil || errY != nil || len(x) != es256CoordLen || len(y) != es256CoordLen {
			return verifyKey{}, errors.New("bad EC coordinates")
		}
		// Build the uncompressed point and let crypto/ecdh-backed parsing
		// reject anything off the curve.
		point := append([]byte{4}, append(x, y...)...)
		pubAny, err := x509.ParsePKIXPublicKey(ecPKIX(point))
		if err != nil {
			return verifyKey{}, err
		}
		pub, ok := pubAny.(*ecdsa.PublicKey)
		if !ok || pub.Curve != elliptic.P256() {
			return verifyKey{}, errors.New("not a P-256 key")
		}
		return verifyKey{alg: algES256, pub: pub}, nil
	case "RSA":
		if k.Alg != "" && k.Alg != algRS256 {
			return verifyKey{}, errors.New("unsupported RSA alg")
		}
		n, errN := b64.DecodeString(k.N)
		e, errE := b64.DecodeString(k.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			return verifyKey{}, errors.New("bad RSA parameters")
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if pub.N.BitLen() < minRSAKeyBits || pub.E < 3 || pub.E%2 == 0 {
			return verifyKey{}, errors.New("weak RSA key")
		}
		return verifyKey{alg: algRS256, pub: pub}, nil
	}
	return verifyKey{}, errors.New("unsupported key type")
}

// ecPKIXPrefix is the DER SubjectPublicKeyInfo header for an uncompressed
// P-256 point (id-ecPublicKey, prime256v1), so the stdlib parser does the
// on-curve check.
var ecPKIXPrefix = []byte{
	0x30, 0x59, 0x30, 0x13, 0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01,
	0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07, 0x03, 0x42, 0x00,
}

func ecPKIX(point []byte) []byte {
	return append(append([]byte(nil), ecPKIXPrefix...), point...)
}

func (v *Verifier) getJSON(ctx context.Context, target string, out any) error {
	// target is the pinned issuer's discovery URL, or a jwks_uri fetchKeys
	// has checked is https on the issuer's own host; the client trusts only
	// the configured bundle and follows no redirect.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) // #nosec G704 -- pinned issuer host only, see above
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKeyFetch, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req) // #nosec G704 -- pinned issuer host only, see above
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKeyFetch, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s answered %d", ErrKeyFetch, target, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDocumentBytes+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKeyFetch, err)
	}
	if len(body) > maxDocumentBytes {
		return fmt.Errorf("%w: %s is larger than %d bytes", ErrKeyFetch, target, maxDocumentBytes)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrKeyFetch, target, err)
	}
	return nil
}
