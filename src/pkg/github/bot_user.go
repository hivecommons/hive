package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// botUserLookupTimeout bounds the one-off bot user lookup behind
// AppBotUserID so an agent launch never hangs on GitHub.
const botUserLookupTimeout = 10 * time.Second

// AppBotUserID returns the GitHub USER id of the App bot account
// ("<slug>[bot]"), or 0 when the client has no App bot or the lookup failed.
// GitHub links `<id>+<login>@users.noreply.github.com` commit emails by this
// user id, which is NOT the App id used for JWT auth (hivecommons-hive[bot] is
// user 280983584 while the App is 3568013), so callers that need linked
// commits must use this value. The first successful lookup is cached for the
// client's lifetime; failures are not cached, so a transient outage is
// retried on the next call.
func (c *Client) AppBotUserID(ctx context.Context) int64 {
	if c == nil {
		return 0
	}
	login := strings.TrimSpace(c.appBotLogin)
	if login == "" {
		return 0
	}
	c.appBotUserMu.Lock()
	defer c.appBotUserMu.Unlock()
	if c.appBotUserID > 0 {
		return c.appBotUserID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, botUserLookupTimeout)
	defer cancel()
	user, _, err := c.client.Users.Get(ctx, login)
	if err != nil {
		c.logger.Warn("could not resolve App bot user id; agent commits fall back to the lane email until the next launch", "login", login, "error", err)
		return 0
	}
	id := user.GetID()
	if id <= 0 {
		c.logger.Warn("App bot user lookup returned no id", "login", login)
		return 0
	}
	c.appBotUserID = id
	return id
}

// selfLoginRetryAfter spaces out retries of a failed GET /user so sweep loops
// that check marker authors many times per cycle do not hammer GitHub.
const selfLoginRetryAfter = 5 * time.Minute

// resolveSelfLogin returns the login of the account the client's token
// authenticates as, learned from GET /user. It returns "" when the lookup
// failed (App installation tokens cannot call it; App clients carry
// appBotLogin instead). A success is cached for the client's lifetime; a
// failure is cached for selfLoginRetryAfter. Concurrent callers share the
// in-flight lookup; a waiter whose context is cancelled returns "" without
// cancelling the lookup.
func (c *Client) resolveSelfLogin(ctx context.Context) string {
	if c == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		login, pending, lookup := c.selfLoginLookupState()
		if lookup {
			break
		}
		if pending == nil {
			return login
		}
		select {
		case <-pending:
		case <-ctx.Done():
			return ""
		}
	}
	// Release waiters even if the lookup panics. Result publication below
	// unlocks first; pending remains owned by this caller until cleanup.
	defer func() {
		c.selfLoginMu.Lock()
		defer c.selfLoginMu.Unlock()
		close(c.selfLoginPending)
		c.selfLoginPending = nil
	}()
	// A caller's cancellation must not abort the shared request or start the
	// failure cooldown for unrelated waiters. Keep the lookup time-bounded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botUserLookupTimeout)
	defer cancel()
	// Only the caller that started the lookup performs network I/O. Waiters
	// share its result without blocking cachedSelfLogin behind the request.
	user, _, err := c.client.Users.Get(ctx, "")
	login := strings.TrimSpace(user.GetLogin())
	c.selfLoginMu.Lock()
	defer c.selfLoginMu.Unlock()
	if err != nil || login == "" {
		c.selfLoginFailedAt = time.Now()
		if c.logger != nil { // bare clients (e.g. tests) may carry no logger
			c.logger.Warn("could not resolve the authenticated login; once-only markers from any author are trusted until it resolves", "error", err)
		}
		return ""
	}
	c.selfLogin = login
	c.selfID = user.GetID()
	return login
}

// selfLoginLookupState returns a cached result, an in-flight lookup to wait
// for, or lookup=true when this caller must resolve and publish the result.
func (c *Client) selfLoginLookupState() (login string, pending <-chan struct{}, lookup bool) {
	c.selfLoginMu.Lock()
	defer c.selfLoginMu.Unlock()
	if c.selfLogin != "" {
		return c.selfLogin, nil, false
	}
	if !c.selfLoginFailedAt.IsZero() && time.Since(c.selfLoginFailedAt) < selfLoginRetryAfter {
		return "", nil, false
	}
	if c.selfLoginPending != nil {
		return "", c.selfLoginPending, false
	}
	c.selfLoginPending = make(chan struct{})
	return "", nil, true
}

// cachedSelfLogin returns the resolved self-login without triggering a lookup.
func (c *Client) cachedSelfLogin() string {
	if c == nil {
		return ""
	}
	c.selfLoginMu.Lock()
	defer c.selfLoginMu.Unlock()
	return c.selfLogin
}

// learnSelfLogin records the author of a comment this client just created.
// GitHub answers a create with the comment, so its author is the account the
// client's token posts as: known even for an App installation token, which
// cannot call GET /user, and even when the configured identity names a
// different App slug. Without it, a hive posting under an unconfigured login
// never recognised its own once-only markers and answered the same comment on
// every sweep.
func (c *Client) learnSelfLogin(created *gh.IssueComment) {
	if c == nil || created == nil {
		return
	}
	login := strings.TrimSpace(created.GetUser().GetLogin())
	if login == "" {
		return
	}
	c.selfLoginMu.Lock()
	defer c.selfLoginMu.Unlock()
	if c.selfLogin == "" {
		c.selfLogin = login
		c.selfID = created.GetUser().GetID()
	}
}

// AuthorIdentity returns the GitHub account the hive's agents act as and its
// stable user id: the App bot ("<slug>[bot]") when the client authenticates
// as a GitHub App, else the account the token belongs to. It resolves at most
// one lookup through the existing cached paths (AppBotUserID,
// resolveSelfLogin); id is 0 when GitHub has not told us yet. Display only
// (#20897): never a token, never an email.
func (c *Client) AuthorIdentity(ctx context.Context) (login string, id int64) {
	if c == nil {
		return "", 0
	}
	if bot := strings.TrimSpace(c.appBotLogin); bot != "" {
		return bot, c.AppBotUserID(ctx)
	}
	login = c.resolveSelfLogin(ctx)
	c.selfLoginMu.Lock()
	defer c.selfLoginMu.Unlock()
	if login == "" {
		login = c.selfLogin
	}
	if login != c.selfLogin {
		return login, 0
	}
	return login, c.selfID
}
