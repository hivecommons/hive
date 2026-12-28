package review

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// readOnlyReleaseTriggers are the workflow triggers whose runs a read-only
// permission release may extend. It is an allowlist: `pull_request_target`,
// `workflow_run`, comment and issue events run with the base repository's
// token on input an outsider controls, and a `workflow_call` workflow runs
// under whatever trigger its caller has. The security review's hold on such
// a workflow may be about that exposure rather than the added scope, which
// no diff can rule out, so the head stays a person's.
var readOnlyReleaseTriggers = map[string]bool{
	"push": true, "pull_request": true, "merge_group": true,
	"schedule": true, "workflow_dispatch": true, "release": true,
}

// WorkflowPermissionsReadOnlyPostState proves, from the whole workflow file
// before and after a change, that the change only grants read-level
// GITHUB_TOKEN scopes (hivecommons/hive#27328). It returns the scopes granted
// ("<scope>: read"), sorted and deduplicated.
//
// WorkflowPermissionsReadOnlyAdditions reads changed lines only, and YAML
// gives an unchanged line a new meaning when a header is inserted above it:
// a bare `permissions:` added over a job's `env:` entries turns
// `contents: write` from a variable into a grant without that line appearing
// in the diff. So everything outside the workflow-level and job-level
// `permissions:` blocks must parse to the same tree in both files, and the
// blocks are compared by what they grant.
//
// It fails closed on anything it cannot read exactly: a second document,
// duplicate keys, anchors and aliases, an unknown scope or level, a removed
// or empty block, or a trigger outside readOnlyReleaseTriggers.
func WorkflowPermissionsReadOnlyPostState(before, after string) (additions []string, ok bool) {
	oldRest, oldGrants, ok := splitWorkflowPermissions(before)
	if !ok {
		return nil, false
	}
	newRest, newGrants, ok := splitWorkflowPermissions(after)
	if !ok || !sameYAMLTree(oldRest, newRest) || !onlyReadOnlyReleaseTriggers(newRest) {
		return nil, false
	}
	for block := range oldGrants {
		if _, kept := newGrants[block]; !kept {
			return nil, false
		}
	}
	for block, grant := range newGrants {
		old, existed := oldGrants[block]
		if !existed && grant.shorthand {
			return nil, false
		}
		for scope := range permissionScopeKeys {
			level := grant.level(scope)
			if level <= old.level(scope) {
				continue
			}
			if grant.shorthand || scope == "id-token" || level != permissionLevelRead {
				return nil, false
			}
			additions = append(additions, scope+": read")
		}
	}
	sort.Strings(additions)
	return slices.Compact(additions), true
}

// permissionGrant is what one `permissions:` block grants. The zero value
// grants nothing, which is also what a block leaves an unlisted scope.
type permissionGrant struct {
	shorthand bool
	all       int
	scopes    map[string]int
}

func (g permissionGrant) level(scope string) int {
	if !g.shorthand {
		return g.scopes[scope]
	}
	if scope == "id-token" && g.all == permissionLevelRead {
		// id-token has no read level; read-all does not grant it.
		return permissionLevelNone
	}
	return g.all
}

func parsePermissionGrant(n *yaml.Node) (permissionGrant, bool) {
	switch n.Kind {
	case yaml.ScalarNode:
		level, ok := permissionShorthandLevels[n.Value]
		return permissionGrant{shorthand: true, all: level}, ok
	case yaml.MappingNode:
		g := permissionGrant{scopes: map[string]int{}}
		for i := 0; i+1 < len(n.Content); i += 2 {
			scope, value := n.Content[i].Value, n.Content[i+1]
			level, known := permissionLevels[value.Value]
			if value.Kind != yaml.ScalarNode || !known || !permissionScopeKeys[scope] {
				return permissionGrant{}, false
			}
			g.scopes[scope] = level
		}
		return g, true
	}
	return permissionGrant{}, false
}

// splitWorkflowPermissions parses a workflow and separates its workflow-level
// and job-level `permissions:` blocks (keyed "" and by job id) from the rest.
func splitWorkflowPermissions(src string) (rest *yaml.Node, grants map[string]permissionGrant, ok bool) {
	dec := yaml.NewDecoder(bytes.NewReader([]byte(src)))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, false
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, nil, false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || !plainYAMLTree(&doc) {
		return nil, nil, false
	}
	grants = map[string]permissionGrant{}
	rest, ok = takePermissions(doc.Content[0], "", grants)
	if !ok {
		return nil, nil, false
	}
	jobs := yamlMapValue(rest, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return nil, nil, false
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		id, job := jobs.Content[i].Value, jobs.Content[i+1]
		if id == "" || job.Kind != yaml.MappingNode {
			return nil, nil, false
		}
		if jobs.Content[i+1], ok = takePermissions(job, id, grants); !ok {
			return nil, nil, false
		}
	}
	return rest, grants, true
}

// takePermissions returns m without its `permissions:` entry, recording that
// entry's grant under block.
func takePermissions(m *yaml.Node, block string, grants map[string]permissionGrant) (*yaml.Node, bool) {
	rest := *m
	rest.Content = nil
	for i := 0; i+1 < len(m.Content); i += 2 {
		key, value := m.Content[i], m.Content[i+1]
		if !strings.EqualFold(key.Value, "permissions") {
			rest.Content = append(rest.Content, key, value)
			continue
		}
		grant, ok := parsePermissionGrant(value)
		if !ok || key.Value != "permissions" {
			return nil, false
		}
		grants[block] = grant
	}
	return &rest, true
}

// plainYAMLTree reports a tree with no anchors, aliases or merge keys and
// only unique scalar keys, so each node means what it says where it stands.
func plainYAMLTree(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.Value == "<<" || seen[key.Value] {
				return false
			}
			seen[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if !plainYAMLTree(child) {
			return false
		}
	}
	return true
}

func sameYAMLTree(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.ShortTag() != b.ShortTag() || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameYAMLTree(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

func yamlMapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func onlyReadOnlyReleaseTriggers(workflow *yaml.Node) bool {
	on := yamlMapValue(workflow, "on")
	if on == nil {
		return false
	}
	var names []string
	switch on.Kind {
	case yaml.ScalarNode:
		names = append(names, on.Value)
	case yaml.SequenceNode:
		for _, n := range on.Content {
			names = append(names, n.Value)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			names = append(names, on.Content[i].Value)
		}
	}
	for _, name := range names {
		if !readOnlyReleaseTriggers[name] {
			return false
		}
	}
	return len(names) > 0
}
