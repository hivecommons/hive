package automerge

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"gopkg.in/yaml.v3"
)

// DCO remediation commits (hivecommons/hive#29175).
//
// The DCO app lets an author sign off an earlier commit of their own with a
// later one, in a repository whose .github/dco.yml allows it. The app's check
// then passes, while the hive still counted the first commit as unsigned and
// refused the merge on every pass. contributorDCOGate accepts the repair, and
// the stage pass that writes `no-dco` asks the same function
// (dcoRemediatedCommits), so the label and the gate cannot disagree.

const (
	// dcoAppConfigPath is the DCO app's config, read from the default branch.
	dcoAppConfigPath = ".github/dco.yml"
	// dcoAppCheckName is the check run the DCO app reports.
	dcoAppCheckName = "DCO"
	// actionsAppSlug is GitHub Actions: a pull request can name one of its
	// own jobs DCO, so a check from it proves nothing about the commits.
	actionsAppSlug = "github-actions"
)

// dcoRemediationRE matches the statement of an individual remediation commit.
// A third-party one opens with "On behalf of" and never matches.
var dcoRemediationRE = regexp.MustCompile(`(?mi)^I, .+ <([^<>\s]+)>, hereby add my Signed-off-by to this commit: ([0-9a-f]{7,40})\s*$`)

// dcoRemediationsNamed returns the SHAs of the commits a later commit by the
// same author signs off. The remediation carries its own author's sign-off,
// and both commits have the same git author email and the same GitHub login.
func dcoRemediationsNamed(commits []*gh.RepositoryCommit) map[string]bool {
	named := map[string]bool{}
	for i, fix := range commits {
		if fix == nil || len(fix.Parents) > 1 || !commitHasAuthorSignoff(fix) {
			continue
		}
		email := strings.TrimSpace(fix.GetCommit().GetAuthor().GetEmail())
		for _, m := range dcoRemediationRE.FindAllStringSubmatch(fix.GetCommit().GetMessage(), -1) {
			if !strings.EqualFold(m[1], email) {
				continue
			}
			for _, earlier := range commits[:i] {
				if earlier != nil && len(earlier.Parents) <= 1 && strings.HasPrefix(earlier.GetSHA(), strings.ToLower(m[2])) &&
					strings.EqualFold(strings.TrimSpace(earlier.GetCommit().GetAuthor().GetEmail()), email) &&
					strings.EqualFold(earlier.GetAuthor().GetLogin(), fix.GetAuthor().GetLogin()) {
					named[earlier.GetSHA()] = true
				}
			}
		}
	}
	return named
}

// dcoRemediatedCommits returns the commits on head that count as signed
// because their own author repaired them: the repository's DCO config allows
// individual remediation and the DCO app's check passed on head. settled is
// false while a repair waits for that check, so the caller asks again. A pull
// request with no remediation commit costs no request.
func (c *Engine) dcoRemediatedCommits(ctx context.Context, owner, repo, head string, commits []*gh.RepositoryCommit) (repaired map[string]bool, settled bool, err error) {
	named := dcoRemediationsNamed(commits)
	if len(named) == 0 {
		return nil, true, nil
	}
	if allowed, err := c.dcoRemediationAllowed(ctx, owner, repo); err != nil || !allowed {
		return nil, err == nil, err
	}
	if passed, err := c.dcoAppCheckPassed(ctx, owner, repo, head); err != nil || !passed {
		return nil, false, err
	}
	return named, true, nil
}

// dcoRemediationAllowed reads allowRemediationCommits.individual from the
// repository's DCO config, or from the organization's .github repository when
// the repository has none, as the DCO app does.
func (c *Engine) dcoRemediationAllowed(ctx context.Context, owner, repo string) (bool, error) {
	for _, name := range []string{repo, ".github"} {
		file, _, resp, err := c.gh.Repositories.GetContents(ctx, owner, name, dcoAppConfigPath, nil)
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("reading %s of %s/%s: %w", dcoAppConfigPath, owner, name, err)
		}
		text, err := file.GetContent()
		if err != nil {
			return false, fmt.Errorf("decoding %s of %s/%s: %w", dcoAppConfigPath, owner, name, err)
		}
		var cfg struct {
			AllowRemediationCommits struct {
				Individual bool `yaml:"individual"`
			} `yaml:"allowRemediationCommits"`
		}
		if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
			return false, fmt.Errorf("parsing %s of %s/%s: %w", dcoAppConfigPath, owner, name, err)
		}
		return cfg.AllowRemediationCommits.Individual, nil
	}
	return false, nil
}

// dcoAppCheckPassed reports whether the DCO app's latest check on head
// succeeded. A missing, running or red check is not a pass.
func (c *Engine) dcoAppCheckPassed(ctx context.Context, owner, repo, head string) (bool, error) {
	if head == "" {
		return false, nil
	}
	runs, _, err := c.gh.Checks.ListCheckRunsForRef(ctx, owner, repo, head, &gh.ListCheckRunsOptions{
		CheckName: gh.Ptr(dcoAppCheckName), Filter: gh.Ptr("latest"), ListOptions: gh.ListOptions{PerPage: 100}})
	if err != nil {
		return false, fmt.Errorf("reading the DCO check of %s/%s@%s: %w", owner, repo, shortSHA(head), err)
	}
	passed := false
	for _, run := range runs.CheckRuns {
		if !hgithub.IsDCOContext(run.GetName()) || run.GetApp().GetSlug() == actionsAppSlug {
			continue
		}
		if run.GetStatus() != "completed" || run.GetConclusion() != "success" {
			return false, nil
		}
		passed = true
	}
	return passed, nil
}
