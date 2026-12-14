package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// Installation account allowlist (hivecommons/hive#22836).
//
// A GitHub App that works repos in more than one org has to be public, and
// GitHub offers no way to restrict who installs a public App. A stranger's
// installation grants nothing in the operator's orgs, but the hive would
// receive validly signed webhooks for it and the App key could mint tokens on
// it. When github.allowed_installation_accounts is set, every installation
// whose account is not on the list is:
//
//   - refused before any token is minted on it (checkInstallationAllowed in
//     every mint path);
//   - dropped at the webhook receiver before any handler runs
//     (WebhookInstallationVerdict);
//   - recorded in a bounded history the dashboard shows, on its installation
//     webhook and by a startup sweep (EnforceInstallationAllowlist);
//   - only when github.remove_off_list_installations opts in, deleted through
//     DELETE /app/installations/{id} with the App JWT at those same points.
//     The uninstall cannot be undone by the hive, so it is off by default.
//
// The allowlist is process-wide rather than per AppAuth: AppAuth is rebuilt
// on key rotation and installation adoption at many call sites, and a guard
// that one of them forgot to carry over would fail open.

// ErrInstallationNotAllowed means a token was asked for on an installation
// whose account is not on github.allowed_installation_accounts. No token is
// minted.
var ErrInstallationNotAllowed = errors.New("github app installation account is not on github.allowed_installation_accounts")

const (
	// rejectedInstallationHistoryMax bounds the rejected-install history kept
	// in memory for the dashboard.
	rejectedInstallationHistoryMax = 50
	// allowlistSweepTimeout bounds one startup sweep (listing plus deletes).
	allowlistSweepTimeout = 60 * time.Second
)

// RejectedInstallation is one installation the allowlist refused.
type RejectedInstallation struct {
	InstallationID int64     `json:"installation_id"`
	AccountID      int64     `json:"account_id"`
	AccountLogin   string    `json:"account_login,omitempty"`
	Source         string    `json:"source"` // webhook, startup, token
	Removed        bool      `json:"removed"`
	Detail         string    `json:"detail,omitempty"`
	At             time.Time `json:"at"`
}

// InstallationAllowlistSnapshot is the dashboard readout.
type InstallationAllowlistSnapshot struct {
	Enabled bool `json:"enabled"`
	// RemoveOffList mirrors github.remove_off_list_installations: false means
	// report-only, and refused installations are never deleted.
	RemoveOffList bool                                `json:"remove_off_list"`
	Accounts      []config.AllowedInstallationAccount `json:"accounts"`
	Rejected      []RejectedInstallation              `json:"rejected"`
}

type installationAccount struct {
	id    int64
	login string
}

type installationAllowlist struct {
	mu       sync.Mutex
	accounts []config.AllowedInstallationAccount
	allowed  map[int64]bool
	// accountOf caches installation ID → owning account. An installation's
	// account never changes, so entries never expire.
	accountOf map[int64]installationAccount
	// protected is the hive's own configured installation: it is refused like
	// any other off-list installation but never deleted, so a typo in the
	// allowlist cannot uninstall the App from the operator's own org.
	protected map[int64]bool
	// removeOffList is github.remove_off_list_installations. Without it the
	// allowlist refuses and reports but never deletes an installation.
	removeOffList bool
	rejected      []RejectedInstallation
}

var installAllowlist = &installationAllowlist{
	allowed:   map[int64]bool{},
	accountOf: map[int64]installationAccount{},
	protected: map[int64]bool{},
}

// SetInstallationAllowlist installs the allowlist from config. An empty list
// turns enforcement off. removeOffList is github.remove_off_list_installations:
// without it refused installations are reported but never deleted.
// protectedInstallationIDs are never deleted either way (the hive's own
// configured installation_id values).
func SetInstallationAllowlist(accounts []config.AllowedInstallationAccount, removeOffList bool, protectedInstallationIDs ...int64) {
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	l.removeOffList = removeOffList
	l.accounts = nil
	l.allowed = map[int64]bool{}
	for _, a := range accounts {
		if a.ID <= 0 {
			continue
		}
		l.accounts = append(l.accounts, a)
		l.allowed[a.ID] = true
	}
	l.protected = map[int64]bool{}
	for _, id := range protectedInstallationIDs {
		if id > 0 {
			l.protected[id] = true
		}
	}
}

// InstallationAllowlistEnabled reports whether an allowlist is configured.
func InstallationAllowlistEnabled() bool {
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.allowed) > 0
}

// InstallationAccountAllowed reports whether accountID may hold an
// installation of this hive's App. With no allowlist every account is.
func InstallationAccountAllowed(accountID int64) bool {
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.allowed) == 0 || l.allowed[accountID]
}

// NoteInstallationAccount records which account owns installationID, as
// learned from a verified webhook payload or an App API response.
func NoteInstallationAccount(installationID, accountID int64, login string) {
	if installationID <= 0 || accountID <= 0 {
		return
	}
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	l.accountOf[installationID] = installationAccount{id: accountID, login: login}
}

// InstallationAllowlistState returns the allowlist and the rejection history,
// newest first.
func InstallationAllowlistState() InstallationAllowlistSnapshot {
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	out := InstallationAllowlistSnapshot{
		Enabled:       len(l.allowed) > 0,
		RemoveOffList: l.removeOffList,
		Accounts:      append([]config.AllowedInstallationAccount{}, l.accounts...),
		Rejected:      make([]RejectedInstallation, 0, len(l.rejected)),
	}
	for i := len(l.rejected) - 1; i >= 0; i-- {
		out.Rejected = append(out.Rejected, l.rejected[i])
	}
	return out
}

// resetInstallationAllowlistForTest clears all allowlist state.
func resetInstallationAllowlistForTest() {
	SetInstallationAllowlist(nil, false)
	l := installAllowlist
	l.mu.Lock()
	defer l.mu.Unlock()
	l.accountOf = map[int64]installationAccount{}
	l.rejected = nil
}

func (l *installationAllowlist) isProtected(installationID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.protected[installationID]
}

func (l *installationAllowlist) removalEnabled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.removeOffList
}

func (l *installationAllowlist) cachedAccount(installationID int64) (installationAccount, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.accountOf[installationID]
	return a, ok
}

// record appends r to the history, replacing an earlier entry for the same
// installation so a repeated delivery does not flood it.
func (l *installationAllowlist) record(r RejectedInstallation) {
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.rejected {
		if l.rejected[i].InstallationID == r.InstallationID && r.InstallationID != 0 {
			if l.rejected[i].Removed && !r.Removed {
				r.Removed = true
			}
			l.rejected = append(l.rejected[:i], l.rejected[i+1:]...)
			break
		}
	}
	l.rejected = append(l.rejected, r)
	if n := len(l.rejected); n > rejectedInstallationHistoryMax {
		l.rejected = append([]RejectedInstallation(nil), l.rejected[n-rejectedInstallationHistoryMax:]...)
	}
}

// checkInstallationAllowed is the mint-path gate: it returns
// ErrInstallationNotAllowed (wrapped) when installationID belongs to an
// account off the allowlist. The account is looked up with the App JWT on
// first use and cached. A failed lookup refuses the mint: a guard that lets a
// token through whenever GitHub is slow is not a guard.
func (a *AppAuth) checkInstallationAllowed(ctx context.Context, jwtClient *gh.Client, installationID int64) error {
	if !InstallationAllowlistEnabled() || installationID <= 0 {
		return nil
	}
	acct, ok := installAllowlist.cachedAccount(installationID)
	if !ok {
		inst, _, err := jwtClient.Apps.GetInstallation(ctx, installationID)
		if err != nil {
			return fmt.Errorf("%w: cannot confirm the account of installation %d: %v", ErrInstallationNotAllowed, installationID, err)
		}
		acct = installationAccount{id: inst.GetAccount().GetID(), login: inst.GetAccount().GetLogin()}
		NoteInstallationAccount(installationID, acct.id, acct.login)
	}
	if InstallationAccountAllowed(acct.id) {
		return nil
	}
	installAllowlist.record(RejectedInstallation{
		InstallationID: installationID, AccountID: acct.id, AccountLogin: acct.login,
		Source: "token", Detail: "token mint refused",
	})
	return fmt.Errorf("%w: installation %d belongs to %s (id %d)", ErrInstallationNotAllowed, installationID, acct.login, acct.id)
}

// RejectInstallation records installationID as refused. Only when
// github.remove_off_list_installations is on, and unless it is the hive's own
// configured installation or the one this auth is using right now (which can
// differ after AdoptInstallationID), it also deletes it with the App JWT.
// It is safe to call for an installation that is already gone.
func (a *AppAuth) RejectInstallation(ctx context.Context, installationID, accountID int64, login, source string) RejectedInstallation {
	r := RejectedInstallation{InstallationID: installationID, AccountID: accountID, AccountLogin: login, Source: source}
	logger := slog.Default()
	if a != nil && a.logger != nil {
		logger = a.logger
	}
	switch {
	case installAllowlist.isProtected(installationID) || (a != nil && installationID == a.InstallationID()):
		r.Detail = "this is the hive's own configured installation; not removed. Add its account to github.allowed_installation_accounts or fix installation_id"
		logger.Error("github app installation is not on the allowlist but is this hive's configured installation; refusing tokens, not removing it",
			"installation_id", installationID, "account", login, "account_id", accountID)
	case !installAllowlist.removalEnabled():
		r.Detail = "not removed: report-only; set github.remove_off_list_installations: true to uninstall off-list installations"
		logger.Warn("github app installation rejected by allowlist; report-only, not removing it",
			"installation_id", installationID, "account", login, "account_id", accountID, "source", source)
	case a == nil || !a.HasKey():
		r.Detail = "not removed: no App private key on this hive"
		logger.Warn("github app installation rejected by allowlist; cannot remove it without the App key",
			"installation_id", installationID, "account", login, "account_id", accountID)
	default:
		if why := a.removalBlocked(ctx); why != "" {
			r.Detail = "not removed: " + why
			logger.Warn("github app installation rejected by allowlist; not removing it",
				"installation_id", installationID, "account", login, "account_id", accountID, "why", why)
			break
		}
		err := a.deleteInstallation(ctx, installationID)
		if err != nil {
			r.Detail = "removal failed: " + err.Error()
			logger.Error("github app installation rejected by allowlist; removal failed",
				"installation_id", installationID, "account", login, "account_id", accountID, "error", err)
		} else {
			r.Removed = true
			logger.Warn("github app installation rejected by allowlist and removed",
				"installation_id", installationID, "account", login, "account_id", accountID, "source", source)
		}
	}
	installAllowlist.record(r)
	return r
}

// removalBlocked returns why this hive must not delete installations of its
// App, or "" when it may. Only the App's owner decides who keeps an
// installation: a hive running on a shared fleet App (owned by an account
// that is not on its own allowlist) would otherwise uninstall every other
// tenant. Such a hive still refuses tokens and drops webhooks for off-list
// installations; it just leaves them installed.
func (a *AppAuth) removalBlocked(ctx context.Context) string {
	id, err := a.Identity(ctx)
	if err != nil {
		return "cannot confirm who owns the App: " + err.Error()
	}
	if id.OwnerID <= 0 {
		return "GET /app returned no owner ID"
	}
	if !InstallationAccountAllowed(id.OwnerID) {
		return fmt.Sprintf("the App is owned by %s (id %d), which is not on github.allowed_installation_accounts; only the App owner's hive removes installations of a shared App", id.Owner, id.OwnerID)
	}
	return ""
}

func (a *AppAuth) deleteInstallation(ctx context.Context, installationID int64) error {
	jwtToken, err := a.generateJWT()
	if err != nil {
		return fmt.Errorf("generating JWT: %w", err)
	}
	ctx, cancel := mintContext(ctx)
	defer cancel()
	resp, err := newJWTClient(jwtToken, a.apiURL).Apps.DeleteInstallation(ctx, installationID)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil // already gone
		}
		return err
	}
	return nil
}

// EnforceInstallationAllowlist lists every installation of this App and
// rejects each whose account is off the allowlist through RejectInstallation,
// which records it and, only with github.remove_off_list_installations,
// deletes it. It is the startup sweep; with no allowlist it does nothing.
func (a *AppAuth) EnforceInstallationAllowlist(ctx context.Context) ([]RejectedInstallation, error) {
	if a == nil || !a.HasKey() || !InstallationAllowlistEnabled() {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, allowlistSweepTimeout)
	defer cancel()
	jwtToken, err := a.generateJWT()
	if err != nil {
		return nil, fmt.Errorf("generating JWT: %w", err)
	}
	client := newJWTClient(jwtToken, a.apiURL)
	var denied []installationAccount
	var deniedIDs []int64
	opts := &gh.ListOptions{PerPage: discoveryListPerPage}
	for page := 0; page < discoveryMaxPages; page++ {
		installs, resp, err := client.Apps.ListInstallations(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("listing app installations: %w", err)
		}
		for _, in := range installs {
			if in == nil || in.GetID() == 0 {
				continue
			}
			acct := installationAccount{id: in.GetAccount().GetID(), login: in.GetAccount().GetLogin()}
			NoteInstallationAccount(in.GetID(), acct.id, acct.login)
			if !InstallationAccountAllowed(acct.id) {
				denied = append(denied, acct)
				deniedIDs = append(deniedIDs, in.GetID())
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	out := make([]RejectedInstallation, 0, len(denied))
	for i, acct := range denied {
		out = append(out, a.RejectInstallation(ctx, deniedIDs[i], acct.id, acct.login, "startup"))
	}
	return out, nil
}

// StartInstallationAllowlistSweep runs EnforceInstallationAllowlist once in
// the background, logging the outcome. A nil auth or no allowlist is a no-op.
// With an allowlist on a public App and no auth, nothing can be swept; the
// caller's other guards still apply.
func StartInstallationAllowlistSweep(ctx context.Context, a *AppAuth, logger *slog.Logger) {
	if a == nil || !a.HasKey() || !InstallationAllowlistEnabled() {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	go func() {
		rejected, err := a.EnforceInstallationAllowlist(ctx)
		if err != nil {
			logger.Error("github app installation allowlist sweep failed", "error", err)
			return
		}
		logger.Info("github app installation allowlist sweep finished", "rejected", len(rejected))
	}()
}

// WebhookInstallationVerdict decides whether a verified webhook delivery may
// reach any handler. With no allowlist every delivery may. Otherwise the
// delivery's account is taken from installation.account, organization, or
// repository.owner (an installation only sees repositories its own account
// owns), and the delivery is dropped when that account is off the list. A
// delivery that names an installation but no account is dropped: the guard
// fails closed. For an `installation` event on an off-list account the
// returned RejectInstall is true and the caller should reject the
// installation (RejectInstallation, which removes it only when opted in).
type WebhookInstallationVerdict struct {
	Allowed        bool
	InstallationID int64
	AccountID      int64
	AccountLogin   string
	Reason         string
	// RejectInstall is set when the delivery itself announces an off-list
	// installation (installation / installation_repositories events, any
	// action but deleted), so the caller rejects it now.
	RejectInstall bool
}

type webhookInstallationPayload struct {
	Action       string `json:"action"`
	Installation *struct {
		ID      int64 `json:"id"`
		Account *struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		} `json:"account"`
	} `json:"installation"`
	Organization *struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"organization"`
	Repository *struct {
		Owner *struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
}

// CheckWebhookInstallation applies the allowlist to a verified delivery. See
// WebhookInstallationVerdict.
func CheckWebhookInstallation(event string, payload []byte) WebhookInstallationVerdict {
	if !InstallationAllowlistEnabled() {
		return WebhookInstallationVerdict{Allowed: true}
	}
	var body webhookInstallationPayload
	if err := json.Unmarshal(payload, &body); err != nil {
		return WebhookInstallationVerdict{Reason: "payload not decodable for the installation allowlist"}
	}
	v := WebhookInstallationVerdict{}
	if body.Installation != nil {
		v.InstallationID = body.Installation.ID
		if acct := body.Installation.Account; acct != nil && acct.ID > 0 {
			v.AccountID, v.AccountLogin = acct.ID, acct.Login
			NoteInstallationAccount(v.InstallationID, acct.ID, acct.Login)
		}
	}
	if v.AccountID == 0 && body.Organization != nil && body.Organization.ID > 0 {
		v.AccountID, v.AccountLogin = body.Organization.ID, body.Organization.Login
	}
	if v.AccountID == 0 && body.Repository != nil && body.Repository.Owner != nil && body.Repository.Owner.ID > 0 {
		v.AccountID, v.AccountLogin = body.Repository.Owner.ID, body.Repository.Owner.Login
	}
	if v.AccountID == 0 && v.InstallationID > 0 {
		if acct, ok := installAllowlist.cachedAccount(v.InstallationID); ok {
			v.AccountID, v.AccountLogin = acct.id, acct.login
		}
	}
	switch {
	case v.AccountID == 0 && v.InstallationID == 0:
		// Not an App installation delivery and no account named (e.g. ping):
		// nothing for the allowlist to judge, and no handler acts on it.
		v.Allowed = true
	case v.AccountID == 0:
		v.Reason = "installation account unknown"
	case InstallationAccountAllowed(v.AccountID):
		v.Allowed = true
	default:
		v.Reason = "installation account not on github.allowed_installation_accounts"
		isInstallEvent := event == "installation" || event == "installation_repositories"
		v.RejectInstall = isInstallEvent && v.InstallationID > 0 && !strings.EqualFold(body.Action, "deleted")
		if !v.RejectInstall && v.InstallationID > 0 {
			installAllowlist.record(RejectedInstallation{
				InstallationID: v.InstallationID, AccountID: v.AccountID, AccountLogin: v.AccountLogin,
				Source: "webhook", Detail: event + " delivery dropped",
			})
		}
	}
	return v
}
