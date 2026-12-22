package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux/agentmode"
)

// ForgejoIntegrationConfig is the forgejo.integration block: git clone and
// push on Forgejo repos authenticate with a JWT that hive signs per token
// tier, instead of the forgejo block's long-lived access token
// (hivecommons/hive#19576).
//
// The operator creates one Forgejo authorized integration per tier, scoped
// to the tier's permission and to the hive's repos, with the claim rule
// sub=hive:<tier>, and publishes the key list `hive forge key-list` renders
// at Issuer. Each integration's audience goes under Audiences, keyed by tier.
// A tier with no audience gets the closest less-privileged tier that has one
// (agentmode.LessPrivilegedTokenTier), never a more-privileged one; a tier
// with none at all cannot clone or push.
type ForgejoIntegrationConfig struct {
	// Issuer is the https origin (no path) that serves the discovery document
	// and key list; it is the iss claim.
	Issuer string `yaml:"issuer"`
	// KeyFile is the absolute path of the RSA signing key (PEM, mode 0600 or
	// 0400, or 0440 with group hive-launch as the /secrets mount presents
	// it; see forgejwt.LaunchGID). It is read at every mint, so replacing the
	// file rotates the key. A cached REST token (rest_audience) is dropped
	// when the file's size or modification time changes.
	KeyFile string `yaml:"key_file"`
	// Audiences maps a token tier (agentmode.KnownTokenTiers) to the aud
	// Forgejo generated for that tier's integration.
	Audiences map[string]string `yaml:"audiences"`
	// ContributorAudiences maps each exact owner/repo to a distinct Forgejo
	// integration scoped to that repository and contributor-level permissions.
	// Its claim rule must require sub=ContributorRelaySubject, and it must be
	// created for ContributorLogin, never for the hive's own user.
	ContributorAudiences map[string]string `yaml:"contributor_audiences,omitempty"`
	// ContributorLogin is the dedicated Forgejo user the shared contributor
	// integrations act as. It must differ from forgejo.login and from the
	// user behind the hive's own token: contributor work done as the hive's
	// user would be trusted as hive-authored (hivecommons/hive#20059).
	// Required when ContributorAudiences is set, and used as the fallback
	// identity for a contributor with no entry in ContributorIdentities
	// (unless RequireContributorIdentity is set).
	ContributorLogin string `yaml:"contributor_login,omitempty"`
	// ContributorIdentities binds individual hive contributors to their own
	// Forgejo users and per-repository integration audiences, so their push,
	// pull request and comment are attributed by Forgejo to that user rather
	// than to the shared ContributorLogin (hivecommons/hive#20827). The key is
	// the contributor's hive login (the relay's GitHubUsername); the value
	// names the Forgejo user and, per exact owner/repo, the audience of a
	// Forgejo integration created for that user and scoped to that
	// repository. A contributor with no entry keeps the shared identity, so
	// existing deployments are unchanged.
	ContributorIdentities map[string]ForgejoContributorIdentityConfig `yaml:"contributor_identities,omitempty"`
	// RequireContributorIdentity refuses a contributor task when the
	// contributor has no ContributorIdentities entry that covers the
	// repository, instead of falling back to the shared ContributorLogin.
	// Off by default, which preserves the shared identity for repositories
	// and contributors without per-person mappings.
	RequireContributorIdentity bool `yaml:"require_contributor_identity,omitempty"`
	// ContributorScopeProbeRepos are extra owner/repo names a contributor
	// credential must not be able to reach, beside the hive's other Forgejo
	// repositories. Forgejo has no API that reports an integration's
	// repositories, so before a contributor credential is handed out the hive
	// reads each of them with it (GET /repos/{repo}) and refuses the
	// credential when Forgejo reports push or admin permission, or when it can
	// read a private or internal one. A hive with one Forgejo repository needs
	// at least one here.
	ContributorScopeProbeRepos []string `yaml:"contributor_scope_probe_repos,omitempty"`
	// RESTAudience is the aud of the integration for the hive's own Forgejo
	// REST calls (work discovery, the relays, merges and the sweeps). When
	// set, those calls send a JWT with sub hive:rest instead of the forgejo
	// block's access token; when empty they keep using the access token
	// (hivecommons/hive#19920). It must differ from every tier audience.
	RESTAudience string `yaml:"rest_audience,omitempty"`
	// QueueAudience is the aud of the integration the forge queue-admission
	// pass acts as (hivecommons/hive#25939). It must be created for a SECOND
	// Forgejo user — a non-author write identity such as the repository or
	// site admin — because the automerge sweep releases a merge only on a
	// label added by someone other than the change request's author, and the
	// hive's own REST identity authors the PRs its relays open. When set, the
	// pass applies the automerge and DCO labels to a change request whose
	// recorded review verdict approves its head once CI is green, through a
	// JWT with sub hive:queue minted for this audience; when empty the pass
	// is off and an approved PR waits for a person to add the labels, as
	// before. It must differ from every tier, REST and contributor audience.
	QueueAudience string `yaml:"queue_audience,omitempty"`
	// ServeKeyList, when true, makes the spoke dashboard serve the discovery
	// document and key list itself, anonymously, at
	// /.well-known/openid-configuration and /jwks.json, rendered from
	// KeyFile and PreviousKeyFiles. Off by default: the operator then hosts
	// the files `hive forge key-list` writes. Only turn it on when Issuer is
	// the dashboard's own https origin (hivecommons/hive#19996).
	ServeKeyList bool `yaml:"serve_key_list,omitempty"`
	// PreviousKeyFiles are keys published in the served key list but never
	// used to mint: the old key after a rotation, or the next key before
	// one, so tokens and Forgejo's cached copy of the list keep working
	// across the switch. Each is a key
	// file in the same form and mode as KeyFile; only its public half is
	// served. They are used only when ServeKeyList is on.
	PreviousKeyFiles []string `yaml:"previous_key_files,omitempty"`
}

// ForgejoContributorIdentityConfig is one contributor's own Forgejo identity:
// the Forgejo user their tasks act as, and the audience of a Forgejo
// integration created for that user and scoped to each repository. Forgejo
// acts on an integration JWT as the integration's user, so a distinct audience
// per (contributor, repository) is what makes the credential per-contributor
// (hivecommons/hive#20827).
type ForgejoContributorIdentityConfig struct {
	// Login is the Forgejo user this contributor's tasks act as. It must
	// differ from forgejo.login, from ContributorLogin and from every other
	// contributor's Login, so Forgejo can tell the contributors apart.
	Login string `yaml:"login"`
	// Audiences maps each exact owner/repo to the audience of an integration
	// created for Login and scoped to that repository.
	Audiences map[string]string `yaml:"audiences,omitempty"`
}

// MaxPreviousKeyFiles caps previous_key_files. A rotation needs one; the cap
// keeps the served key list far below the 16 KiB Forgejo reads of it.
const MaxPreviousKeyFiles = 4

// Validate checks the block. A nil block (the default) is valid: the
// forgejo block's access token is used.
func (c *ForgejoIntegrationConfig) Validate() error {
	if c == nil {
		return nil
	}
	const field = "forgejo.integration"
	u, err := url.Parse(strings.TrimSpace(c.Issuer))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s.issuer: %q must be https://host[:port] with no path, query or fragment", field, c.Issuer)
	}
	if k := strings.TrimSpace(c.KeyFile); k == "" || !filepath.IsAbs(k) {
		return fmt.Errorf("%s.key_file: %q must be an absolute path to the RSA signing key", field, c.KeyFile)
	}
	if err := c.validatePreviousKeyFiles(field); err != nil {
		return err
	}
	if len(c.Audiences) == 0 && len(c.ContributorAudiences) == 0 && len(c.ContributorIdentities) == 0 && !c.ServeKeyList {
		return fmt.Errorf("%s.audiences: at least one token tier needs the audience of its Forgejo integration", field)
	}
	if c.RESTAudience != "" && strings.TrimSpace(c.RESTAudience) == "" {
		return fmt.Errorf("%s.rest_audience: audience is blank", field)
	}
	if c.QueueAudience != "" && strings.TrimSpace(c.QueueAudience) == "" {
		return fmt.Errorf("%s.queue_audience: audience is blank", field)
	}
	rest := strings.TrimSpace(c.RESTAudience)
	queue := strings.TrimSpace(c.QueueAudience)
	// The queue integration acts as a second Forgejo user, so it can never
	// share the REST integration's audience either.
	if queue != "" && queue == rest {
		return fmt.Errorf("%s.queue_audience: same audience as rest_audience; the queue identity is a separate integration for a non-author user", field)
	}
	for _, tier := range c.tiers() {
		if !slices.Contains(agentmode.KnownTokenTiers, agentmode.TokenTier(tier)) {
			return fmt.Errorf("%s.audiences: unknown token tier %q (want one of %s)", field, tier, knownTokenTierList())
		}
		aud := strings.TrimSpace(c.Audiences[tier])
		if aud == "" {
			return fmt.Errorf("%s.audiences.%s: audience is empty", field, tier)
		}
		// The REST integration and a tier's integration are separate, each
		// pinned to its own sub; one audience for both is a copy-paste slip
		// that Forgejo would only refuse at the first REST call.
		if rest != "" && aud == rest {
			return fmt.Errorf("%s.rest_audience: same audience as audiences.%s; the REST integration needs its own", field, tier)
		}
		if queue != "" && aud == queue {
			return fmt.Errorf("%s.queue_audience: same audience as audiences.%s; the queue identity's integration needs its own", field, tier)
		}
	}
	seen := make(map[string]string, len(c.ContributorAudiences))
	if queue != "" {
		seen[queue] = "queue_audience"
	}
	for repo, value := range c.ContributorAudiences {
		if !validForgejoOwnerRepo(repo) {
			return fmt.Errorf("%s.contributor_audiences: invalid owner/repo %q", field, repo)
		}
		aud := strings.TrimSpace(value)
		if aud == "" {
			return fmt.Errorf("%s.contributor_audiences.%s: audience is empty", field, repo)
		}
		if other, ok := seen[aud]; ok {
			return fmt.Errorf("%s.contributor_audiences: repositories %s and %s share an audience", field, other, repo)
		}
		if aud == rest && rest != "" {
			return fmt.Errorf("%s.contributor_audiences.%s: audience is also used for REST", field, repo)
		}
		for tier, tierAud := range c.Audiences {
			if aud == strings.TrimSpace(tierAud) {
				return fmt.Errorf("%s.contributor_audiences.%s: audience is also used for tier %s", field, repo, tier)
			}
		}
		seen[aud] = "contributor_audiences." + repo
	}
	if err := c.validateContributorIdentities(field, seen, rest); err != nil {
		return err
	}
	return c.validateContributorIdentity(field)
}

// ContributorRelaySubject is the sub claim of a contributor task credential.
// It differs from the hive's own contributor tier (hive:contributor), so a
// contributor credential never satisfies a hive tier integration's claim rule.
const ContributorRelaySubject = "hive:relay-contributor"

// validateContributorIdentity checks contributor_login and
// contributor_scope_probe_repos.
func (c *ForgejoIntegrationConfig) validateContributorIdentity(field string) error {
	login := strings.TrimSpace(c.ContributorLogin)
	if len(c.ContributorAudiences) > 0 && login == "" {
		return fmt.Errorf("%s.contributor_login: required with contributor_audiences; name the dedicated Forgejo user the contributor integrations act as, never the hive's own user", field)
	}
	if login != c.ContributorLogin || strings.ContainsAny(login, " \t\r\n/") {
		return fmt.Errorf("%s.contributor_login: invalid Forgejo login %q", field, c.ContributorLogin)
	}
	for _, repo := range c.ContributorScopeProbeRepos {
		if !validForgejoOwnerRepo(repo) {
			return fmt.Errorf("%s.contributor_scope_probe_repos: invalid owner/repo %q", field, repo)
		}
		if _, ok := c.ContributorAudiences[repo]; ok {
			return fmt.Errorf("%s.contributor_scope_probe_repos: %s has a contributor audience; a probe repository must be one no contributor credential may write", field, repo)
		}
	}
	return nil
}

// validateContributorIdentities checks contributor_identities: each map key is
// a valid hive contributor login, each Forgejo login is valid and distinct from
// the shared contributor_login and from every other identity, and no audience
// is shared with a tier, REST or another contributor repository. seen carries
// the audiences already claimed by contributor_audiences and is extended here.
func (c *ForgejoIntegrationConfig) validateContributorIdentities(field string, seen map[string]string, rest string) error {
	if len(c.ContributorIdentities) == 0 {
		return nil
	}
	byKey := make(map[string]string, len(c.ContributorIdentities))
	byLogin := make(map[string]string, len(c.ContributorIdentities))
	for contributor, ident := range c.ContributorIdentities {
		key := strings.TrimSpace(contributor)
		if key == "" || key != contributor || strings.ContainsAny(key, " \t\r\n/\\?#%") {
			return fmt.Errorf("%s.contributor_identities: invalid contributor login %q", field, contributor)
		}
		if other, ok := byKey[strings.ToLower(key)]; ok {
			return fmt.Errorf("%s.contributor_identities: contributor %s is listed twice (%s and %s)", field, key, other, contributor)
		}
		byKey[strings.ToLower(key)] = key

		login := strings.TrimSpace(ident.Login)
		if login == "" || login != ident.Login || strings.ContainsAny(login, " \t\r\n/") {
			return fmt.Errorf("%s.contributor_identities.%s.login: invalid Forgejo login %q", field, key, ident.Login)
		}
		if shared := strings.TrimSpace(c.ContributorLogin); shared != "" && strings.EqualFold(login, shared) {
			return fmt.Errorf("%s.contributor_identities.%s.login: %q is contributor_login, the shared identity; a per-contributor identity needs its own Forgejo user", field, key, login)
		}
		if other, ok := byLogin[strings.ToLower(login)]; ok {
			return fmt.Errorf("%s.contributor_identities: contributors %s and %s share Forgejo login %q", field, other, key, login)
		}
		byLogin[strings.ToLower(login)] = key

		for repo, value := range ident.Audiences {
			if !validForgejoOwnerRepo(repo) {
				return fmt.Errorf("%s.contributor_identities.%s.audiences: invalid owner/repo %q", field, key, repo)
			}
			aud := strings.TrimSpace(value)
			if aud == "" {
				return fmt.Errorf("%s.contributor_identities.%s.audiences.%s: audience is empty", field, key, repo)
			}
			holder := "contributor_identities." + key + "." + repo
			if other, ok := seen[aud]; ok {
				return fmt.Errorf("%s.contributor_identities.%s.audiences.%s: audience is also used by %s", field, key, repo, other)
			}
			if aud == rest && rest != "" {
				return fmt.Errorf("%s.contributor_identities.%s.audiences.%s: audience is also used for REST", field, key, repo)
			}
			for tier, tierAud := range c.Audiences {
				if aud == strings.TrimSpace(tierAud) {
					return fmt.Errorf("%s.contributor_identities.%s.audiences.%s: audience is also used for tier %s", field, key, repo, tier)
				}
			}
			seen[aud] = holder
		}
	}
	return nil
}

// ContributorIdentityFor resolves the Forgejo identity a contributor's task
// credential for repo must act as.
//
// mapped is false when the contributor has no contributor_identities entry and
// RequireContributorIdentity is off: the caller then uses the shared
// ContributorLogin and contributor_audiences, which is the pre-#20827
// behavior. err is non-nil when the task must be refused: the contributor is
// mapped but the identity has no audience for repo, or the contributor has no
// entry while RequireContributorIdentity is on.
func (c *ForgejoIntegrationConfig) ContributorIdentityFor(repo, contributor string) (login, audience string, mapped bool, err error) {
	if c == nil {
		return "", "", false, nil
	}
	contributor = strings.TrimSpace(contributor)
	key, ok := c.ContributorIdentityKey(contributor)
	if !ok {
		if c.RequireContributorIdentity {
			return "", "", false, fmt.Errorf("no Forgejo contributor identity for %q; add forgejo.integration.contributor_identities.%s or turn off require_contributor_identity", contributor, contributor)
		}
		return "", "", false, nil
	}
	ident := c.ContributorIdentities[key]
	login = strings.TrimSpace(ident.Login)
	audience = strings.TrimSpace(ident.Audiences[repo])
	if audience == "" {
		return "", "", true, fmt.Errorf("contributor %q is mapped to Forgejo user %q but has no audience for repository %q; add forgejo.integration.contributor_identities.%s.audiences.%s", contributor, login, repo, contributor, repo)
	}
	return login, audience, true, nil
}

// ContributorIdentityKey returns the contributor_identities key for a hive
// contributor login, matched case-insensitively as ContributorIdentityFor
// matches it; ok is false when the contributor has no entry.
func (c *ForgejoIntegrationConfig) ContributorIdentityKey(contributor string) (string, bool) {
	contributor = strings.TrimSpace(contributor)
	if c == nil || contributor == "" {
		return "", false
	}
	for key := range c.ContributorIdentities {
		if strings.EqualFold(strings.TrimSpace(key), contributor) {
			return key, true
		}
	}
	return "", false
}

// ContributorIdentityLogins lists every per-contributor Forgejo login, for the
// sweeps that must not treat a contributor's automerge label, approval or
// authored PR as a trusted person's (#20827, #21125). The shared
// ContributorLogin is not included; callers that need it add it separately.
func (c *ForgejoIntegrationConfig) ContributorIdentityLogins() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.ContributorIdentities))
	for _, ident := range c.ContributorIdentities {
		if login := strings.TrimSpace(ident.Login); login != "" {
			out = append(out, login)
		}
	}
	sort.Strings(out)
	return out
}

// HasContributorAudienceForRepo reports whether repo has any per-contributor
// audience, used by the catalog when no shared audience exists.
func (c *ForgejoIntegrationConfig) HasContributorAudienceForRepo(repo string) bool {
	if c == nil {
		return false
	}
	for _, ident := range c.ContributorIdentities {
		if strings.TrimSpace(ident.Audiences[repo]) != "" {
			return true
		}
	}
	return false
}

// validForgejoOwnerRepo reports whether repo is a plain owner/repo.
func validForgejoOwnerRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != "" && strings.TrimSpace(repo) == repo &&
		!strings.ContainsAny(repo, " \t\r\n\\?#%") && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".."
}

// ValidateContributorLogin requires forgejo.login beside contributor
// audiences and refuses a contributor_login that names it. The check against
// the user behind the hive's token (the #20059 binding) runs when a
// contributor credential is resolved.
func (f ForgejoConfig) ValidateContributorLogin() error {
	in := f.Integration
	if in == nil || (len(in.ContributorAudiences) == 0 && len(in.ContributorIdentities) == 0) {
		return nil
	}
	hive := strings.TrimSpace(f.Login)
	if hive == "" {
		if len(in.ContributorAudiences) > 0 {
			return fmt.Errorf("forgejo.login: required with forgejo.integration.contributor_audiences, so a contributor credential can be told apart from the hive's own user")
		}
		// A per-contributor-only configuration has no shared credential to
		// tell apart; the hive's own login is resolved and checked when a
		// credential is issued.
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(in.ContributorLogin), hive) {
		return fmt.Errorf("forgejo.integration.contributor_login: %q is forgejo.login, the hive's own user; contributor integrations need a separate Forgejo user", in.ContributorLogin)
	}
	for contributor, ident := range in.ContributorIdentities {
		if strings.EqualFold(strings.TrimSpace(ident.Login), hive) {
			return fmt.Errorf("forgejo.integration.contributor_identities.%s.login: %q is forgejo.login, the hive's own user; contributor integrations need a separate Forgejo user", contributor, ident.Login)
		}
	}
	return nil
}

// validatePreviousKeyFiles checks previous_key_files: each an absolute path,
// none repeated and none equal to key_file, and at most MaxPreviousKeyFiles.
func (c *ForgejoIntegrationConfig) validatePreviousKeyFiles(field string) error {
	if len(c.PreviousKeyFiles) == 0 {
		return nil
	}
	if !c.ServeKeyList {
		return fmt.Errorf("%s.previous_key_files: only the served key list uses it; set serve_key_list: true, or publish the old key with hive forge key-list --key", field)
	}
	if len(c.PreviousKeyFiles) > MaxPreviousKeyFiles {
		return fmt.Errorf("%s.previous_key_files: %d keys listed, at most %d", field, len(c.PreviousKeyFiles), MaxPreviousKeyFiles)
	}
	seen := map[string]bool{filepath.Clean(strings.TrimSpace(c.KeyFile)): true}
	for i, p := range c.PreviousKeyFiles {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return fmt.Errorf("%s.previous_key_files[%d]: %q must be an absolute path to an RSA signing key", field, i, c.PreviousKeyFiles[i])
		}
		if seen[filepath.Clean(p)] {
			return fmt.Errorf("%s.previous_key_files[%d]: %q is key_file or is listed twice", field, i, c.PreviousKeyFiles[i])
		}
		seen[filepath.Clean(p)] = true
	}
	return nil
}

// PreviousKeyPaths is PreviousKeyFiles trimmed, for the served key list.
func (c *ForgejoIntegrationConfig) PreviousKeyPaths() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.PreviousKeyFiles))
	for _, p := range c.PreviousKeyFiles {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

// IssuerOrigin is Issuer without a trailing slash, the exact iss value.
func (c *ForgejoIntegrationConfig) IssuerOrigin() string {
	if c == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(c.Issuer), "/")
}

func (c *ForgejoIntegrationConfig) tiers() []string {
	tiers := make([]string, 0, len(c.Audiences))
	for t := range c.Audiences {
		tiers = append(tiers, t)
	}
	sort.Strings(tiers)
	return tiers
}

// knownTokenTierList is agentmode.KnownTokenTiers joined for an error message.
func knownTokenTierList() string {
	names := make([]string, 0, len(agentmode.KnownTokenTiers))
	for _, t := range agentmode.KnownTokenTiers {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}
