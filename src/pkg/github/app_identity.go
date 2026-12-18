package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AppIdentity is who the authenticated GitHub App is, as GitHub reports it for
// GET /app with an App JWT: the account that OWNS the App (where its
// Permissions & events page lives), the App's slug, and the permissions the
// App itself declares.
//
// The owner is deliberately separate from the installation account. A hive's
// installation usually belongs to the org the hive works on, but an App can be
// owned by one org and installed on another. The permission banner used to
// assume the App lived under the installation account, which produced a
// settings URL for the wrong org and 404ed. GET /app is the only source that
// names the true owner.
type AppIdentity struct {
	// Owner is owner.login of the App (a user or organization login).
	Owner string
	// OwnerID is owner.id of the App: the numeric account ID the
	// installation allowlist matches (hivecommons/hive#22836).
	OwnerID int64
	// OwnerType is "User" or "Organization" for Owner, selecting the personal
	// or organization settings URL form.
	OwnerType string
	// Slug is the App's URL slug.
	Slug string
	// Permissions is the App-level permission map (name -> "read"/"write"/
	// "admin"). It is what the App DECLARES, which can differ from what a given
	// installation has accepted.
	Permissions map[string]string
}

// appIdentityTTL bounds how long an App identity is cached. App ownership and
// declared permissions change only when an owner edits the App, and GET /app
// costs a JWT call, so an hour is frequent enough for a banner to catch up
// without adding traffic to every preflight.
const appIdentityTTL = time.Hour

// Identity resolves the authenticated App's owner, slug and declared
// permissions, caching the answer for appIdentityTTL.
//
// An error means GitHub could not be asked (or the reply lacked the owner or
// slug). Callers MUST treat that as "do not link anywhere": a guessed owner
// produces a 404 that sends an operator to the wrong place, which is worse
// than no link at all.
func (a *AppAuth) Identity(ctx context.Context) (AppIdentity, error) {
	if a == nil || a.key == nil {
		return AppIdentity{}, errors.New("GitHub App auth not configured")
	}
	a.mu.RLock()
	if a.appIdentity != nil && time.Since(a.appIdentityAt) < appIdentityTTL {
		cached := *a.appIdentity
		a.mu.RUnlock()
		return cached, nil
	}
	a.mu.RUnlock()

	jwtToken, err := a.generateJWT()
	if err != nil {
		return AppIdentity{}, fmt.Errorf("generating JWT: %w", err)
	}
	mintCtx, cancel := mintContext(ctx)
	defer cancel()
	client := newJWTClient(jwtToken, a.apiURL)
	app, _, err := client.Apps.Get(mintCtx, "")
	if err != nil {
		return AppIdentity{}, fmt.Errorf("resolving the authenticated App: %w", err)
	}
	owner := strings.TrimSpace(app.GetOwner().GetLogin())
	slug := strings.TrimSpace(app.GetSlug())
	if owner == "" || slug == "" {
		return AppIdentity{}, fmt.Errorf("GET /app returned owner %q and slug %q; both are needed for a settings link", owner, slug)
	}
	id := AppIdentity{
		Owner:       owner,
		OwnerID:     app.GetOwner().GetID(),
		OwnerType:   strings.TrimSpace(app.GetOwner().GetType()),
		Slug:        slug,
		Permissions: installationPermissionMap(app.GetPermissions()),
	}
	a.mu.Lock()
	a.appIdentity = &id
	a.appIdentityAt = time.Now()
	a.mu.Unlock()
	return id, nil
}
