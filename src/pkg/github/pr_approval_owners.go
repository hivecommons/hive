package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"gopkg.in/yaml.v3"
)

// Who may approve a path, as Prow decides it.
//
// The hive checks a person's dashboard approval against these rules, and —
// only where the owner has confirmed the mechanism
// (review.operator_approval_labels.label_write) — writes Prow's `lgtm` and
// `approved` for an approver they take (pr_decision_operator.go). Prow takes
// an `approved` label that its own bot did not add as approval in itself and
// asks no OWNERS file again, so the check here is the only one: it must never
// name an approver Prow would refuse. It follows kubernetes-sigs/prow
// pkg/repoowners and pkg/plugins/approve, read at 52df65096139:
//
//   - an OWNERS file that names anybody or any label at its top level is that
//     alone; its `filters` count only when the top level is empty;
//   - a filter covers the paths, relative to its file's directory, that its
//     pattern matches, and every matching filter adds its approvers;
//   - the approvers of a path are those of every OWNERS file from its directory
//     up to the root, or up to a file with `no_parent_owners`, which stops the
//     walk only once somebody has been found;
//   - an alias stands for its members and is expanded once, never again;
//   - OWNERS files in some directories, and symlinked ones, are not read.
//
// Where the hive cannot tell what Prow would read it refuses. That covers a
// file it cannot parse, and a key Prow would match in another letter case.

// Limits of the read.
const (
	// prFilesListMax is the most files GitHub lists for a pull request. A list
	// that long may be cut, so the rule cannot be checked on it.
	prFilesListMax = 3000
	// ownersRefusalPathsShown is how many paths a refusal names.
	ownersRefusalPathsShown = 3
)

const (
	ownersFileName        = "OWNERS"
	ownersAliasesFileName = "OWNERS_ALIASES"
	ownersEverythingRule  = ".*"
	gitBlobType           = "blob"
	gitSymlinkMode        = "120000"
)

// ownersIgnoredDirs are the directories whose OWNERS files Prow does not read
// unless its configuration says otherwise.
var ownersIgnoredDirs = []*regexp.Regexp{regexp.MustCompile(`\.git$`), regexp.MustCompile(`_output$`), regexp.MustCompile(`vendor/.*/.*`)}

// ownersPeople are the keys of an OWNERS file, or of one filter in it, that
// make it say something.
var ownersPeople = []string{"approvers", "reviewers", "required_reviewers", "advisory_approvers", "labels"}

// ownersYAMLBooleans are the bare words Prow's YAML reader takes for a truth
// value and not for a name.
var ownersYAMLBooleans = []string{"y", "yes", "on", "n", "no", "off"}

// ownersRule is one set of approvers in an OWNERS file: for every path under
// its directory (match nil), or for those the pattern matches.
type ownersRule struct {
	match     *regexp.Regexp
	approvers []string
}

// ownersApproveFile is what an OWNERS file says about approving.
type ownersApproveFile struct {
	rules          []ownersRule
	noParentOwners bool
}

// ownersTree is a repository's OWNERS files by directory ("." for the root),
// aliases already expanded.
type ownersTree map[string]ownersApproveFile

// approversOf is everybody Prow takes an approval of p from, lower-cased.
func (t ownersTree) approversOf(p string) map[string]bool {
	found := map[string]bool{}
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		file := t[dir]
		below := p
		if dir != "." {
			below = strings.TrimPrefix(p, dir+"/")
		}
		for _, rule := range file.rules {
			if rule.match == nil || rule.match.MatchString(below) {
				for _, login := range rule.approvers {
					found[login] = true
				}
			}
		}
		if dir == "." || file.noParentOwners && len(found) > 0 {
			return found
		}
	}
}

// parseOwnersFile reads an OWNERS file.
func parseOwnersFile(data []byte, aliases map[string][]string) (ownersApproveFile, error) {
	top, err := ownersMapping(data, append([]string{"options", "filters"}, ownersPeople...))
	if err != nil {
		return ownersApproveFile{}, err
	}
	var out ownersApproveFile
	if options := top["options"]; options != nil {
		keys, err := ownersKeys(options, []string{"no_parent_owners"})
		if err != nil {
			return ownersApproveFile{}, err
		}
		if v := keys["no_parent_owners"]; v != nil {
			if err := v.Decode(&out.noParentOwners); err != nil {
				return ownersApproveFile{}, fmt.Errorf("no_parent_owners: %w", err)
			}
		}
	}
	approvers, says, err := ownersApprovers(top, aliases)
	if err != nil {
		return ownersApproveFile{}, err
	}
	if says {
		out.rules = []ownersRule{{approvers: approvers}}
		return out, nil
	}
	filters := top["filters"]
	if filters == nil {
		return out, nil
	}
	if filters.Kind != yaml.MappingNode {
		return ownersApproveFile{}, errors.New("filters is not a mapping")
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(filters.Content); i += 2 {
		pattern := filters.Content[i].Value
		if seen[pattern] {
			return ownersApproveFile{}, fmt.Errorf("filter %q is given twice", pattern)
		}
		seen[pattern] = true
		keys, err := ownersKeys(filters.Content[i+1], ownersPeople)
		if err != nil {
			return ownersApproveFile{}, fmt.Errorf("filter %q: %w", pattern, err)
		}
		rule := ownersRule{}
		if rule.approvers, _, err = ownersApprovers(keys, aliases); err != nil {
			return ownersApproveFile{}, fmt.Errorf("filter %q: %w", pattern, err)
		}
		if pattern != ownersEverythingRule {
			if rule.match, err = regexp.Compile(pattern); err != nil {
				continue // Prow skips a pattern that does not compile
			}
		}
		out.rules = append(out.rules, rule)
	}
	return out, nil
}

// parseOwnersAliases reads OWNERS_ALIASES: the members of each alias.
func parseOwnersAliases(data []byte) (map[string][]string, error) {
	top, err := ownersMapping(data, []string{"aliases"})
	if err != nil || top["aliases"] == nil {
		return nil, err
	}
	node := top["aliases"]
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("aliases is not a mapping")
	}
	out := map[string][]string{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		members, err := ownersLogins(node.Content[i+1])
		if err != nil {
			return nil, fmt.Errorf("alias %q: %w", node.Content[i].Value, err)
		}
		alias := ownersLogin(node.Content[i].Value)
		if _, twice := out[alias]; twice {
			return nil, fmt.Errorf("alias %q is given twice", alias)
		}
		out[alias] = members
	}
	return out, nil
}

// ownersApprovers is the approvers keys name, aliases expanded, and whether
// keys say anything at all.
func ownersApprovers(keys map[string]*yaml.Node, aliases map[string][]string) (approvers []string, says bool, err error) {
	for _, key := range ownersPeople {
		names, err := ownersLogins(keys[key])
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", key, err)
		}
		says = says || len(names) > 0
		if key != "approvers" {
			continue
		}
		for _, name := range names {
			if members, alias := aliases[name]; alias {
				approvers = append(approvers, members...)
			} else {
				approvers = append(approvers, name)
			}
		}
	}
	return approvers, says, nil
}

// ownersMapping parses a file whose top level is a mapping; an empty file says
// nothing.
func ownersMapping(data []byte, known []string) (map[string]*yaml.Node, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	return ownersKeys(doc.Content[0], known)
}

// ownersKeys is the known keys of a mapping.
func ownersKeys(node *yaml.Node, known []string) (map[string]*yaml.Node, error) {
	if node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("not a mapping")
	}
	out := map[string]*yaml.Node{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if slices.Contains(known, key) {
			if out[key] != nil {
				return nil, fmt.Errorf("%s is given twice", key)
			}
			out[key] = node.Content[i+1]
		} else if key == "<<" || slices.ContainsFunc(known, func(k string) bool { return strings.EqualFold(k, key) }) {
			return nil, fmt.Errorf("key %q cannot be read with certainty", key)
		}
	}
	return out, nil
}

// ownersLogins is a list of names, as Prow normalises logins.
func ownersLogins(node *yaml.Node) ([]string, error) {
	if node == nil || node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, errors.New("not a list")
	}
	var out []string
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || item.Style == 0 && slices.Contains(ownersYAMLBooleans, strings.ToLower(item.Value)) {
			return nil, errors.New("not a list of names")
		}
		out = append(out, ownersLogin(item.Value))
	}
	return out, nil
}

func ownersLogin(name string) string {
	return strings.ToLower(strings.TrimPrefix(name, "@"))
}

// ownersApproverOfChangedPaths reports whether actor may approve every path the
// pull request changes, by the OWNERS files at the tip of the base branch (a
// pull request that edits them does not decide who may approve it). It returns
// why actor may not. When the diff or an OWNERS file cannot be read it errors,
// so a label is never written on a rule the hive could not read.
func (c *Client) ownersApproverOfChangedPaths(ctx context.Context, owner, name string, number int, actor, base string) (string, error) {
	ctx = WithRESTCaller(ctx, "hive:pr_approval_owners")
	changed, err := c.pullRequestChangedPaths(ctx, owner, name, number)
	if err != nil {
		return "", err
	}
	if len(changed) == 0 {
		return "", fmt.Errorf("%s/%s#%d changed no files, so its OWNERS approvers cannot be read", owner, name, number)
	}
	tree, err := c.readOwnersTree(ctx, owner, name, base, changed)
	if err != nil {
		return "", err
	}
	var uncovered []string
	for _, p := range changed {
		if !tree.approversOf(p)[ownersLogin(actor)] {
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

// ownersFilesIn picks out of one repository listing the OWNERS files that
// cover changed paths, by directory, and the aliases file: Prow does not read
// a symlinked OWNERS file, one in an ignored directory, or one that covers
// nothing asked about.
func ownersFilesIn(listing *gh.Tree, changed []string) (files map[string]*gh.TreeEntry, aliases *gh.TreeEntry) {
	covering := map[string]bool{}
	for _, p := range changed {
		for dir := path.Dir(p); ; dir = path.Dir(dir) {
			covering[dir] = true
			if dir == "." {
				break
			}
		}
	}
	files = map[string]*gh.TreeEntry{}
	for _, e := range listing.Entries {
		p := e.GetPath()
		if e.GetType() != gitBlobType {
			continue
		}
		if p == ownersAliasesFileName {
			aliases = e
		}
		dir := path.Dir(p)
		if path.Base(p) != ownersFileName || !covering[dir] || e.GetMode() == gitSymlinkMode || ownersDirIgnored(dir) {
			continue
		}
		files[dir] = e
	}
	return files, aliases
}

// readOwnersAliases reads OWNERS_ALIASES, nil when the repository has none.
// A symlinked aliases file is an error: the hive does not follow it.
func (c *Client) readOwnersAliases(ctx context.Context, owner, name string, e *gh.TreeEntry) (map[string][]string, error) {
	if e == nil {
		return nil, nil
	}
	full := owner + "/" + name
	if e.GetMode() == gitSymlinkMode {
		return nil, fmt.Errorf("%s of %s is a symbolic link, which the hive does not follow", ownersAliasesFileName, full)
	}
	data, _, err := c.client.Git.GetBlobRaw(ctx, owner, name, e.GetSHA())
	if err != nil {
		return nil, fmt.Errorf("reading %s of %s: %w", e.GetPath(), full, err)
	}
	aliases, err := parseOwnersAliases(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s of %s: %w", ownersAliasesFileName, full, err)
	}
	return aliases, nil
}

// ownersReadAttempts bounds how often one OWNERS-tree read is tried and
// ownersReadRetryDelay is the pause before the first retry, growing linearly.
// Variables so tests do not sleep.
var (
	ownersReadAttempts   = 3
	ownersReadRetryDelay = 500 * time.Millisecond
)

// retryOwnersRead runs read again on a transient failure (a truncated
// response, a timeout or a 5xx), so one flaky read does not leave an approval
// recorded but not queued (hivecommons/hive#29513). Unlike the listing
// sweeps, it does not special-case quota refusals or spent deadlines: a spent
// deadline exits at once through the select below, and the whole loop is
// capped at three attempts and ~1.5s of backoff.
func retryOwnersRead(ctx context.Context, read func() error) error {
	var err error
	for attempt := 1; attempt <= ownersReadAttempts; attempt++ {
		if err = read(); err == nil {
			return nil
		}
		transient := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isRetryableGitHubError(err)
		if !transient || attempt == ownersReadAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt) * ownersReadRetryDelay):
		}
	}
	return err
}

// readOwnersTree reads the OWNERS files that cover changed, all at one commit
// of base. One listing of the repository says which exist, so a pull request
// that touches many directories costs no more reads than there are files.
func (c *Client) readOwnersTree(ctx context.Context, owner, name, base string, changed []string) (ownersTree, error) {
	full := owner + "/" + name
	var ref *gh.Reference
	err := retryOwnersRead(ctx, func() (err error) {
		ref, _, err = c.client.Git.GetRef(ctx, owner, name, "heads/"+base)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reading the base branch of %s: %w", full, err)
	}
	var listing *gh.Tree
	err = retryOwnersRead(ctx, func() (err error) {
		listing, _, err = c.client.Git.GetTree(ctx, owner, name, ref.GetObject().GetSHA(), true)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("listing the files of %s: %w", full, err)
	}
	if listing.GetTruncated() {
		return nil, fmt.Errorf("%s has too many files to find its OWNERS files", full)
	}
	files, aliasesFile := ownersFilesIn(listing, changed)
	aliases, err := c.readOwnersAliases(ctx, owner, name, aliasesFile)
	if err != nil {
		return nil, err
	}
	tree := ownersTree{}
	for dir, e := range files {
		data, _, err := c.client.Git.GetBlobRaw(ctx, owner, name, e.GetSHA())
		if err != nil {
			return nil, fmt.Errorf("reading %s of %s: %w", e.GetPath(), full, err)
		}
		if tree[dir], err = parseOwnersFile(data, aliases); err != nil {
			return nil, fmt.Errorf("parsing %s of %s: %w", e.GetPath(), full, err)
		}
	}
	return tree, nil
}

// ownersDirIgnored reports a directory Prow does not enter: it, or one above
// it, is on the list.
func ownersDirIgnored(dir string) bool {
	for ; dir != "."; dir = path.Dir(dir) {
		if slices.ContainsFunc(ownersIgnoredDirs, func(re *regexp.Regexp) bool { return re.MatchString(dir) }) {
			return true
		}
	}
	return false
}

// pullRequestChangedPaths lists every path the pull request changes. The old
// side of a rename is one too: Prow asks about the new name alone, and asking
// about both can only refuse more.
func (c *Client) pullRequestChangedPaths(ctx context.Context, owner, name string, number int) ([]string, error) {
	var out []string
	listed := 0
	opts := &gh.ListOptions{PerPage: listPerPage}
	for {
		page, resp, err := c.client.PullRequests.ListFiles(ctx, owner, name, number, opts)
		if err != nil {
			return nil, fmt.Errorf("reading the changed files of %s/%s#%d: %w", owner, name, number, err)
		}
		if listed += len(page); listed >= prFilesListMax {
			return nil, fmt.Errorf("%s/%s#%d changes %d files or more, too many to check its OWNERS approvers", owner, name, number, prFilesListMax)
		}
		for _, f := range page {
			for _, p := range []string{f.GetFilename(), f.GetPreviousFilename()} {
				if p != "" {
					out = append(out, p)
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}
