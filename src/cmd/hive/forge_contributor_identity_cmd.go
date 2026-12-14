package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/forgejwt"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
)

// contributorIdentitySubcommand manages the per-contributor Forgejo
// identities of forgejo.integration.contributor_identities
// (hivecommons/hive#20827, #21072):
//
//	hive forge contributor-identity check  [-config F] [-contributor NAME] [-repo OWNER/REPO] [-login LOGIN -audience AUD]
//	hive forge contributor-identity set    [-config F] -contributor NAME -repo OWNER/REPO -audience AUD [-login LOGIN]
//	hive forge contributor-identity remove [-config F] -contributor NAME [-repo OWNER/REPO]
//
// check mints each configured contributor credential (or a candidate
// audience) and runs the checks the contributor hub runs before it hands one
// out. set checks a new audience the same way and writes it only when it
// passes, which is how an integration is added or rotated without a hand
// edit. remove drops a mapping after its integration is revoked in Forgejo.
// Forgejo has no API that creates an authorized integration, so the
// integration itself is still created with `forgejo admin user
// create-authorized-integration` or in the Forgejo UI.
const contributorIdentitySubcommand = "contributor-identity"

// contributorIdentityCheckTimeout bounds the mint and check of one identity,
// as the hub bounds its own.
const contributorIdentityCheckTimeout = 45 * time.Second

const contributorIdentityUsage = `usage:
  hive forge contributor-identity check  [-config FILE] [-contributor NAME] [-repo OWNER/REPO] [-login LOGIN -audience AUD]
  hive forge contributor-identity set    [-config FILE] -contributor NAME -repo OWNER/REPO -audience AUD [-login LOGIN]
  hive forge contributor-identity remove [-config FILE] -contributor NAME [-repo OWNER/REPO]`

// contributorIdentity is one contributor credential: the hive contributor it
// is for, the Forgejo login it must act as, and the audience of the
// integration for one repository. Shared marks the shared contributor_login.
type contributorIdentity struct {
	Contributor string
	Shared      bool
	Login       string
	Repo        string
	Audience    string
}

func (id contributorIdentity) String() string {
	who := id.Contributor
	switch {
	case id.Shared && who == "":
		who = "(shared)"
	case id.Shared:
		who += " (shared)"
	}
	return fmt.Sprintf("%s -> %s on %s, audience %s", who, id.Login, id.Repo, id.Audience)
}

// contributorIdentityMinter mints the task credential for id and checks it as
// the contributor hub does before handing one out, returning the credential.
type contributorIdentityMinter func(ctx context.Context, cfg *config.Config, id contributorIdentity) (string, error)

// mintContributorIdentityCredential is the hub's Forgejo mint and check
// (dashboard mintTaskToken) for one identity: the repository's config and
// transport checks, a JWT for the audience with the contributor relay
// subject, and forge.VerifyForgejoContributorCredential against the hive's
// own login and the same probe repositories.
func mintContributorIdentityCredential(ctx context.Context, cfg *config.Config, id contributorIdentity) (string, error) {
	if err := cfg.ValidateForgejoContributorRepo(id.Repo); err != nil {
		return "", err
	}
	in := cfg.Forgejo.Integration
	signer := forgejwt.Signer{Issuer: forgejwt.Issuer(in.IssuerOrigin()), KeyFile: strings.TrimSpace(in.KeyFile)}
	tok, err := signer.Mint(forgejwt.Audience(id.Audience), config.ContributorRelaySubject)
	if err != nil {
		return "", err
	}
	hive, err := forgejoHiveLogin(ctx, cfg, id.Repo)
	if err != nil {
		return "", fmt.Errorf("resolve the hive's own Forgejo login: %w", err)
	}
	if _, err := forge.VerifyForgejoContributorCredential(ctx, forge.ForgejoContributorCheck{
		BaseURL:          cfg.ForgeURLForRepo(id.Repo),
		Token:            tok,
		Repo:             id.Repo,
		HiveLogin:        hive,
		ContributorLogin: id.Login,
		ProbeRepos:       cfg.ForgejoContributorProbeRepos(id.Repo),
	}); err != nil {
		return "", err
	}
	return tok, nil
}

func runForgeContributorIdentity(args []string, stdout, stderr io.Writer, mint contributorIdentityMinter) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, contributorIdentityUsage)
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("forge contributor-identity "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", resolveDefaultConfigPath(os.Getenv(hiveConfigEnv)), "path to hive.yaml")
	contributor := fs.String("contributor", "", "the contributor's hive login (the contributor_identities key)")
	repo := fs.String("repo", "", "exact owner/repo")
	login := fs.String("login", "", "the contributor's Forgejo user")
	audience := fs.String("audience", "", "the audience of the integration created for that user and repository")
	switch action {
	case "check", "set", "remove":
	default:
		fmt.Fprintln(stderr, contributorIdentityUsage)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	c, r, l, a := strings.TrimSpace(*contributor), strings.TrimSpace(*repo), strings.TrimSpace(*login), strings.TrimSpace(*audience)
	usage := func(msg string) int {
		fmt.Fprintf(stderr, "forge contributor-identity %s: %s\n%s\n", action, msg, contributorIdentityUsage)
		return 2
	}
	if fs.NArg() > 0 {
		return usage("unexpected argument " + fs.Arg(0))
	}
	switch {
	case action == "check" && a == "" && l != "":
		return usage("-login is only used with -audience")
	case action == "check" && a != "" && (c == "" || r == ""):
		return usage("-audience needs -contributor and -repo")
	case action == "set" && (c == "" || r == "" || a == ""):
		return usage("set needs -contributor, -repo and -audience")
	case action == "remove" && c == "":
		return usage("remove needs -contributor")
	case action == "remove" && (l != "" || a != ""):
		return usage("remove takes only -contributor and -repo")
	}

	cfg, err := config.LoadWithDashboardOverlay(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "forge contributor-identity: load %s: %v\n", *configPath, err)
		return 1
	}
	in := cfg.Forgejo.Integration
	if in == nil {
		fmt.Fprintf(stderr, "forge contributor-identity: %s has no forgejo.integration block\n", *configPath)
		return 1
	}
	switch action {
	case "check":
		return checkContributorIdentities(cfg, c, r, l, a, stdout, stderr, mint)
	case "set":
		return setContributorIdentity(cfg, c, r, l, a, stdout, stderr, mint)
	default:
		return removeContributorIdentity(cfg, c, r, stdout, stderr)
	}
}

// contributorIdentityRow is one line of check: an identity to mint and check,
// or the refusal the hub would give the contributor before minting.
type contributorIdentityRow struct {
	id      contributorIdentity
	refused error
}

// contributorIdentityRows lists what check covers. With no contributor, every
// contributor_identities entry's repositories, then the shared
// contributor_login's contributor_audiences repositories. With a contributor,
// what the hub resolves for that contributor on each repository it could be
// assigned (config.ForgejoContributorCredentialFor), refusals included. repo
// narrows either list to one repository.
func contributorIdentityRows(cfg *config.Config, contributor, repo string) []contributorIdentityRow {
	in := cfg.Forgejo.Integration
	want := func(r string) bool { return repo == "" || r == repo }
	var rows []contributorIdentityRow
	if contributor == "" {
		for _, key := range slices.Sorted(maps.Keys(in.ContributorIdentities)) {
			ident := in.ContributorIdentities[key]
			for _, r := range slices.Sorted(maps.Keys(ident.Audiences)) {
				if want(r) {
					rows = append(rows, contributorIdentityRow{id: contributorIdentity{Contributor: key, Login: strings.TrimSpace(ident.Login), Repo: r, Audience: strings.TrimSpace(ident.Audiences[r])}})
				}
			}
		}
		for _, r := range slices.Sorted(maps.Keys(in.ContributorAudiences)) {
			if want(r) {
				rows = append(rows, contributorIdentityRow{id: contributorIdentity{Shared: true, Login: strings.TrimSpace(in.ContributorLogin), Repo: r, Audience: strings.TrimSpace(in.ContributorAudiences[r])}})
			}
		}
		return rows
	}
	key, mapped := in.ContributorIdentityKey(contributor)
	repos := map[string]bool{}
	if repo != "" {
		repos[repo] = true
	} else {
		for r := range in.ContributorAudiences {
			repos[r] = true
		}
		if mapped {
			for r := range in.ContributorIdentities[key].Audiences {
				repos[r] = true
			}
		}
	}
	name := contributor
	if mapped {
		name = key
	}
	for _, r := range slices.Sorted(maps.Keys(repos)) {
		aud, login, err := cfg.ForgejoContributorCredentialFor(r, contributor)
		if login == "" && mapped {
			login = strings.TrimSpace(in.ContributorIdentities[key].Login)
		}
		rows = append(rows, contributorIdentityRow{
			id:      contributorIdentity{Contributor: name, Shared: !mapped, Login: login, Repo: r, Audience: aud},
			refused: err,
		})
	}
	return rows
}

func checkContributorIdentities(cfg *config.Config, contributor, repo, login, audience string, stdout, stderr io.Writer, mint contributorIdentityMinter) int {
	var rows []contributorIdentityRow
	if audience != "" {
		id, err := candidateContributorIdentity(cfg.Forgejo.Integration, contributor, repo, login, audience)
		if err != nil {
			fmt.Fprintf(stderr, "forge contributor-identity check: %v\n", err)
			return 1
		}
		rows = []contributorIdentityRow{{id: id}}
	} else {
		rows = contributorIdentityRows(cfg, contributor, repo)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stderr, "forge contributor-identity check: no contributor credential matches; nothing to check")
		return 1
	}
	refused := 0
	for _, row := range rows {
		err := row.refused
		if err == nil {
			err = mintOne(cfg, row.id, mint)
		}
		if err != nil {
			refused++
			fmt.Fprintf(stdout, "refused  %s: %v\n", row.id, err)
			continue
		}
		fmt.Fprintf(stdout, "ok       %s\n", row.id)
	}
	fmt.Fprintf(stdout, "%d checked, %d refused\n", len(rows), refused)
	if refused > 0 {
		return 1
	}
	return 0
}

// mintOne mints and checks one identity under contributorIdentityCheckTimeout.
func mintOne(cfg *config.Config, id contributorIdentity, mint contributorIdentityMinter) error {
	ctx, cancel := context.WithTimeout(context.Background(), contributorIdentityCheckTimeout)
	defer cancel()
	_, err := mint(ctx, cfg, id)
	return err
}

// candidateContributorIdentity is the identity an audience not yet in the
// config would give contributor on repo. The Forgejo login is the
// contributor's mapped login, or login for a contributor with no entry; a
// mapped contributor keeps their Forgejo user, since their other audiences
// belong to integrations of that user.
func candidateContributorIdentity(in *config.ForgejoIntegrationConfig, contributor, repo, login, audience string) (contributorIdentity, error) {
	key, mapped := in.ContributorIdentityKey(contributor)
	if !mapped {
		if login == "" {
			return contributorIdentity{}, fmt.Errorf("%s has no contributor_identities entry; name its Forgejo user with -login", contributor)
		}
		return contributorIdentity{Contributor: contributor, Login: login, Repo: repo, Audience: audience}, nil
	}
	current := strings.TrimSpace(in.ContributorIdentities[key].Login)
	if login != "" && !strings.EqualFold(login, current) {
		return contributorIdentity{}, fmt.Errorf("%s is mapped to Forgejo user %s, not %s; remove the mapping first to move it to another user", key, current, login)
	}
	return contributorIdentity{Contributor: key, Login: current, Repo: repo, Audience: audience}, nil
}

func setContributorIdentity(cfg *config.Config, contributor, repo, login, audience string, stdout, stderr io.Writer, mint contributorIdentityMinter) int {
	in := cfg.Forgejo.Integration
	id, err := candidateContributorIdentity(in, contributor, repo, login, audience)
	if err != nil {
		fmt.Fprintf(stderr, "forge contributor-identity set: %v\n", err)
		return 1
	}
	previous := strings.TrimSpace(in.ContributorIdentities[id.Contributor].Audiences[repo])
	if previous == audience {
		fmt.Fprintf(stdout, "unchanged  %s\n", id)
		return 0
	}
	if err := mintOne(cfg, id, mint); err != nil {
		fmt.Fprintf(stdout, "refused  %s: %v\n", id, err)
		fmt.Fprintln(stderr, "forge contributor-identity set: the config was not changed")
		return 1
	}
	next := maps.Clone(in.ContributorIdentities)
	if next == nil {
		next = map[string]config.ForgejoContributorIdentityConfig{}
	}
	audiences := maps.Clone(next[id.Contributor].Audiences)
	if audiences == nil {
		audiences = map[string]string{}
	}
	audiences[repo] = audience
	next[id.Contributor] = config.ForgejoContributorIdentityConfig{Login: id.Login, Audiences: audiences}
	if err := saveContributorIdentities(cfg, next); err != nil {
		fmt.Fprintf(stderr, "forge contributor-identity set: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "set      %s\n", id)
	if previous != "" {
		fmt.Fprintf(stdout, "replaced audience %s: delete that integration of Forgejo user %s once tasks have picked up the new one (a task credential lives up to an hour), or now to cut them off\n", previous, id.Login)
	}
	return 0
}

func removeContributorIdentity(cfg *config.Config, contributor, repo string, stdout, stderr io.Writer) int {
	in := cfg.Forgejo.Integration
	key, mapped := in.ContributorIdentityKey(contributor)
	if !mapped {
		fmt.Fprintf(stderr, "forge contributor-identity remove: %s has no contributor_identities entry\n", contributor)
		return 1
	}
	ident := in.ContributorIdentities[key]
	next := maps.Clone(in.ContributorIdentities)
	var removed []string
	if repo != "" {
		aud, ok := ident.Audiences[repo]
		if !ok {
			fmt.Fprintf(stderr, "forge contributor-identity remove: %s has no audience for %s\n", key, repo)
			return 1
		}
		audiences := maps.Clone(ident.Audiences)
		delete(audiences, repo)
		next[key] = config.ForgejoContributorIdentityConfig{Login: ident.Login, Audiences: audiences}
		removed = []string{strings.TrimSpace(aud)}
	} else {
		delete(next, key)
		for _, r := range slices.Sorted(maps.Keys(ident.Audiences)) {
			removed = append(removed, strings.TrimSpace(ident.Audiences[r]))
		}
	}
	if err := saveContributorIdentities(cfg, next); err != nil {
		fmt.Fprintf(stderr, "forge contributor-identity remove: %v\n", err)
		return 1
	}
	if repo != "" {
		fmt.Fprintf(stdout, "removed  %s's audience for %s; %s stays mapped to Forgejo user %s, so the hub refuses it on %s instead of using the shared contributor_login\n", key, repo, key, ident.Login, repo)
	} else {
		fmt.Fprintf(stdout, "removed  %s (Forgejo user %s)\n", key, ident.Login)
		if !in.RequireContributorIdentity && len(in.ContributorAudiences) > 0 {
			fmt.Fprintf(stdout, "%s now gets the shared contributor_login on repositories with a contributor_audiences entry; set require_contributor_identity to refuse instead\n", key)
		}
	}
	if len(removed) > 0 {
		fmt.Fprintf(stdout, "revoke it in Forgejo too: delete the integration(s) %s of user %s\n", strings.Join(removed, ", "), ident.Login)
	}
	return 0
}

// saveContributorIdentities validates the config with identities in place of
// contributor_identities and saves it the way a dashboard settings save does
// (config.Config.Save). On a validation error nothing is written.
func saveContributorIdentities(cfg *config.Config, identities map[string]config.ForgejoContributorIdentityConfig) error {
	in := cfg.Forgejo.Integration
	previous := in.ContributorIdentities
	in.ContributorIdentities = identities
	if err := errors.Join(in.Validate(), cfg.Forgejo.ValidateContributorLogin()); err != nil {
		in.ContributorIdentities = previous
		return fmt.Errorf("the new contributor_identities are invalid, the config was not changed: %w", err)
	}
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("save %s: %w", cfg.SourcePath, err)
	}
	return nil
}
