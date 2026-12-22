package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/forgejwt"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
)

// forgejoRESTSubject is the sub claim of the hive's own Forgejo REST JWT. The
// operator's REST integration matches it with --claim-eq sub=hive:rest, so a
// tier's git token is refused there and this token is refused by every tier's
// integration.
const forgejoRESTSubject = forgejwt.SubjectPrefix + "rest"

// forgejoQueueSubject is the sub claim of the Forgejo REST JWT the queue
// admission pass sends (hivecommons/hive#25939). The operator's queue
// integration matches it with --claim-eq sub=hive:queue and is created for a
// second Forgejo user — a non-author write identity — because the automerge
// sweep releases a merge only on a label added by someone other than the
// change request's author, and the hive's own REST identity authors the PRs
// its relays open.
const forgejoQueueSubject = forgejwt.SubjectPrefix + "queue"

// forgejoRESTRefreshMargin is how long before expiry a cached REST JWT is
// minted again, so a client built just before expiry still has time to work.
const forgejoRESTRefreshMargin = 10 * time.Minute

// forgejoRESTSource is the token source reported for a minted REST JWT.
const forgejoRESTSource = "forgejo.integration.rest_audience"

// forgejoQueueSource is the token source reported for a minted queue JWT.
const forgejoQueueSource = "forgejo.integration.queue_audience"

// forgejoRESTNow is the clock for minting and refresh; tests replace it.
var forgejoRESTNow = time.Now

type forgejoRESTKey struct{ issuer, keyFile, audience string }

// forgejoRESTKeyStamp identifies one version of the signing key file by its
// size and modification time, so a cached token is not reused after the key
// file is replaced.
type forgejoRESTKeyStamp struct {
	size    int64
	modTime int64
}

type forgejoRESTEntry struct {
	token string
	exp   time.Time
	stamp forgejoRESTKeyStamp
}

var forgejoRESTCache = struct {
	mu sync.Mutex
	m  map[forgejoRESTKey]forgejoRESTEntry
}{m: map[forgejoRESTKey]forgejoRESTEntry{}}

// forgejoRESTToken is the token the hive's Forgejo REST adapters send. With
// forgejo.integration.rest_audience set it is a one-hour JWT for that
// integration, reused until forgejoRESTRefreshMargin before it expires; with
// no rest_audience it is the forgejo block's access token, as before
// (hivecommons/hive#19920).
func forgejoRESTToken(cfg *config.Config) (token, source string, err error) {
	in := cfg.Forgejo.Integration
	aud := ""
	if in != nil {
		aud = strings.TrimSpace(in.RESTAudience)
	}
	if aud == "" {
		return cfg.Forgejo.Credentials().Governor().Resolve()
	}
	return forgejoIntegrationToken(cfg, aud, forgejoRESTSubject, forgejoRESTSource)
}

// forgejoQueueToken is the token the forge queue-admission pass sends: a JWT
// for the forgejo.integration.queue_audience integration, which the operator
// creates for a second, non-author Forgejo user (hivecommons/hive#25939). An
// empty queue_audience is an error: the caller only reaches for this token
// when the pass is configured on.
func forgejoQueueToken(cfg *config.Config) (token, source string, err error) {
	in := cfg.Forgejo.Integration
	aud := ""
	if in != nil {
		aud = strings.TrimSpace(in.QueueAudience)
	}
	if aud == "" {
		return "", forgejoQueueSource, fmt.Errorf("%s: queue_audience is not set", forgejoQueueSource)
	}
	return forgejoIntegrationToken(cfg, aud, forgejoQueueSubject, forgejoQueueSource)
}

// forgejoIntegrationToken mints (or reuses) the one-hour JWT for one of the
// hive's Forgejo REST integrations: audience aud, subject sub, reported as
// source. It shares the REST cache — the key carries the audience, so the
// REST and queue tokens never collide — and the key-file stamp rule: a
// replaced key file drops every token it signed.
func forgejoIntegrationToken(cfg *config.Config, aud, sub, source string) (token string, outSource string, err error) {
	in := cfg.Forgejo.Integration
	key := forgejoRESTKey{issuer: in.IssuerOrigin(), keyFile: strings.TrimSpace(in.KeyFile), audience: aud}
	now := forgejoRESTNow()

	// The key file is read at every mint, so replacing it rotates the key. A
	// cached token is reused only while the file is the one it was signed
	// with; a file that cannot be stat'd skips the cache and the mint below
	// reports the error.
	var stamp forgejoRESTKeyStamp
	fi, statErr := os.Stat(key.keyFile)
	if statErr == nil {
		stamp = forgejoRESTKeyStamp{size: fi.Size(), modTime: fi.ModTime().UnixNano()}
	}

	forgejoRESTCache.mu.Lock()
	defer forgejoRESTCache.mu.Unlock()
	if e, ok := forgejoRESTCache.m[key]; ok && statErr == nil && e.stamp == stamp && now.Add(forgejoRESTRefreshMargin).Before(e.exp) {
		return e.token, source, nil
	}
	signer := forgejwt.Signer{Issuer: forgejwt.Issuer(key.issuer), KeyFile: key.keyFile, Now: func() time.Time { return now }}
	tok, err := signer.Mint(forgejwt.Audience(aud), sub)
	if err != nil {
		delete(forgejoRESTCache.m, key)
		return "", source, fmt.Errorf("%s: %w", source, err)
	}
	if statErr != nil {
		delete(forgejoRESTCache.m, key)
		return tok, source, nil
	}
	forgejoRESTCache.m[key] = forgejoRESTEntry{token: tok, exp: now.Add(forgejwt.Lifetime), stamp: stamp}
	return tok, source, nil
}

// resolveForgeRESTToken is the REST token for a forge block: the Forgejo one
// goes through forgejoRESTToken, the others resolve gov as before.
func resolveForgeRESTToken(cfg *config.Config, kind forge.Kind, gov cruxconfig.TokenSource) (token, source string, err error) {
	if kind == forge.KindForgejo {
		return forgejoRESTToken(cfg)
	}
	return gov.Resolve()
}
