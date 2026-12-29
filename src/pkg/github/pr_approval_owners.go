package github

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"gopkg.in/yaml.v3"
)

// Prow's approve plugin takes a `/approve` only from an approver the
// repository's OWNERS files name for the changed paths, and its lgtm plugin
// refuses the author's own `/lgtm`. The dashboard's approval labels
// (pr_decision_operator.go) keep both rules, so a person's approval relayed
// through the hive carries no more weight on GitHub than the same person's
// commands would have: the hive App writes the labels only for an actor the
// OWNERS files on the base branch name as an approver of every path the
// diff touches (as Prow reads them: a pull request that edits OWNERS does not
// decide who may approve it), never for the pull request's own author. Prow refused the
// hive's relayed commands because its account is neither
// (hivecommons/hive#27854); a relayed approval may not widen that.

// ownersApprovalFile is the subset of a Prow OWNERS file the approval-label
// write reads: the top-level approvers and the catch-all ".*" filter's, the
// same reading the workflow model makes of one (workflowmodel/ingest's
// owners). A pattern filter's extra approvers are not matched per file;
// missing them can only refuse a label Prow might have accepted, never write
// one Prow would have refused.
type ownersApprovalFile struct {
	Approvers []string `yaml:"approvers"`
	Filters   map[string]struct {
		Approvers []string `yaml:"approvers"`
	} `yaml:"filters"`
	// NoParentOwners stops a path's approvers at this file: the ones named
	// further up do not count.
	Options struct {
		NoParentOwners bool `yaml:"no_parent_owners"`
	} `yaml:"options"`
}

// Limits of the approval's changed-path read.
const (
	// prFilesListMax is the most files GitHub lists for a pull request. A
	// list that long may be cut, so the rule cannot be checked on it.
	prFilesListMax = 3000
	// ownersRefusalPathsShown is how many paths a refusal names.
	ownersRefusalPathsShown = 3
)

// ownersApprovalAliases is the subset of OWNERS_ALIASES the same read
// expands: a root alias names the approvers an OWNERS file means by it.
type ownersApprovalAliases struct {
	Aliases map[string][]string `yaml:"aliases"`
}

// ownersApproverOfChangedPaths reports whether actor is an approver, per the
// repository's OWNERS files at ref (the base branch), of every path the pull request's diff
// touches. A path's approvers are the union of the approvers the OWNERS
// files name from the repository root down to the path's own directory
// (Prow's rule: an OWNERS file covers its subtree), or up to the first with
// no_parent_owners, with the root OWNERS_ALIASES expanded. It returns why actor is not one; when the diff or
// an OWNERS file cannot be read it errors, so a label is never written on a
// rule the hive could not read.
func (c *Client) ownersApproverOfChangedPaths(ctx context.Context, owner, name string, number int, actor, ref string) (string, error) {
	changed, err := c.pullRequestChangedPaths(ctx, owner, name, number)
	if err != nil {
		return "", err
	}
	if len(changed) == 0 {
		return "", fmt.Errorf("%s/%s#%d changed no files, so its OWNERS approvers cannot be read", owner, name, number)
	}
	aliases, err := c.ownersApprovalAliases(ctx, owner, name, ref)
	if err != nil {
		return "", err
	}
	dirs := map[string]bool{".": true}
	for _, p := range changed {
		for d := path.Dir(p); ; d = path.Dir(d) {
			dirs[d] = true
			if d == "." {
				break
			}
		}
	}
	approvers, noParents := map[string]map[string]bool{}, map[string]bool{}
	for d := range dirs {
		names, stop, err := c.ownersFileApprovers(ctx, owner, name, d, ref)
		if err != nil {
			return "", err
		}
		set := map[string]bool{}
		for _, n := range names {
			ownersApproverName(set, n, aliases, 0)
		}
		approvers[d], noParents[d] = set, stop
	}
	var uncovered []string
	for _, p := range changed {
		union := map[string]bool{}
		for d := path.Dir(p); ; d = path.Dir(d) {
			for m := range approvers[d] {
				union[m] = true
			}
			if d == "." || noParents[d] {
				break
			}
		}
		if !ownersApproverHas(union, actor) {
			uncovered = append(uncovered, p)
		}
	}
	if len(uncovered) == 0 {
		return "", nil
	}
	paths := strings.Join(uncovered[:min(len(uncovered), ownersRefusalPathsShown)], ", ")
	if more := len(uncovered) - ownersRefusalPathsShown; more > 0 {
		paths += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("%s is not an OWNERS approver for %s", actor, paths), nil
}

// ownersApproverName puts name in set, or every member of the alias it names
// (aliases may name aliases; a cycle or a chain past the depth stops there).
func ownersApproverName(set map[string]bool, name string, aliases map[string][]string, depth int) {
	name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	if name == "" || depth > 4 {
		return
	}
	if members, ok := aliases[name]; ok {
		for _, m := range members {
			ownersApproverName(set, m, aliases, depth+1)
		}
		return
	}
	set[name] = true
}

// ownersApproverHas reports whether set names login, case-insensitively as
// GitHub treats logins.
func ownersApproverHas(set map[string]bool, login string) bool {
	for m := range set {
		if strings.EqualFold(m, login) {
			return true
		}
	}
	return false
}

// ownersFileApprovers reads the approvers the OWNERS file of dir ("." or ""
// for the repository root, else a slash-separated directory) names at ref.
// A directory without an OWNERS file names none. stop is its no_parent_owners.
func (c *Client) ownersFileApprovers(ctx context.Context, owner, name, dir, ref string) (approvers []string, stop bool, err error) {
	file := "OWNERS"
	if dir != "." && dir != "" {
		file = dir + "/OWNERS"
	}
	data, err := c.ownersFileContent(ctx, owner, name, file, ref)
	if err != nil || data == "" {
		return nil, false, err
	}
	var parsed ownersApprovalFile
	if err := yaml.Unmarshal([]byte(data), &parsed); err != nil {
		return nil, false, fmt.Errorf("parsing %s/%s/%s: %w", owner, name, file, err)
	}
	out := append([]string(nil), parsed.Approvers...)
	if f, ok := parsed.Filters[".*"]; ok {
		out = append(out, f.Approvers...)
	}
	return out, parsed.Options.NoParentOwners, nil
}

// ownersApprovalAliases reads the root OWNERS_ALIASES at ref; a repository
// without one has none.
func (c *Client) ownersApprovalAliases(ctx context.Context, owner, name, ref string) (map[string][]string, error) {
	data, err := c.ownersFileContent(ctx, owner, name, "OWNERS_ALIASES", ref)
	if err != nil || data == "" {
		return nil, err
	}
	var parsed ownersApprovalAliases
	if err := yaml.Unmarshal([]byte(data), &parsed); err != nil {
		return nil, fmt.Errorf("parsing %s/%s/OWNERS_ALIASES: %w", owner, name, err)
	}
	return parsed.Aliases, nil
}

// ownersFileContent reads one repository file at ref; an absent file is "".
func (c *Client) ownersFileContent(ctx context.Context, owner, name, file, ref string) (string, error) {
	opts := &gh.RepositoryContentGetOptions{}
	if strings.TrimSpace(ref) != "" {
		opts.Ref = ref
	}
	fc, _, resp, err := c.client.Repositories.GetContents(WithRESTCaller(ctx, "hive:pr_approval_owners"), owner, name, file, opts)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return "", nil
		}
		return "", fmt.Errorf("reading %s/%s/%s: %w", owner, name, file, err)
	}
	if fc == nil {
		return "", nil // a directory, not a file
	}
	content, err := fc.GetContent()
	if err != nil {
		return "", fmt.Errorf("decoding %s/%s/%s: %w", owner, name, file, err)
	}
	return content, nil
}

// pullRequestChangedPaths lists every path the pull request's diff touches,
// both sides of a rename included: Prow's approve plugin asks for an
// approver of every path the diff changes.
func (c *Client) pullRequestChangedPaths(ctx context.Context, owner, name string, number int) ([]string, error) {
	var out []string
	listed := 0
	opts := &gh.ListOptions{PerPage: listPerPage}
	for {
		page, resp, err := c.client.PullRequests.ListFiles(WithRESTCaller(ctx, "hive:pr_approval_owners"), owner, name, number, opts)
		if err != nil {
			return nil, fmt.Errorf("reading the changed files of %s/%s#%d: %w", owner, name, number, err)
		}
		if listed += len(page); listed >= prFilesListMax {
			return nil, fmt.Errorf("%s/%s#%d changes %d files or more, too many to check its OWNERS approvers", owner, name, number, prFilesListMax)
		}
		for _, f := range page {
			if p := strings.TrimSpace(f.GetFilename()); p != "" {
				out = append(out, p)
			}
			if p := strings.TrimSpace(f.GetPreviousFilename()); p != "" {
				out = append(out, p)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}
