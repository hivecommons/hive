package adminmcp

import (
	"fmt"
	"sort"
	"strings"
)

// auto_merge.update's repo_required_checks: one repository's own required
// checks (auto_merge.repos.<owner/repo>.required_checks). The endpoint takes
// it per repository ({"owner/repo": ["check", ...] | null}) and leaves
// repositories it is not sent alone, so the op sends only the repositories
// that change.

const amRepoChecksKey = "repo_required_checks"

func amRepoChecksSchema() map[string]any {
	list := map[string]any{"type": "array", "items": stringSchema(), "minItems": 1}
	return map[string]any{"type": "object", "description": "owner/repo to the exact names of the checks the merge sweeps treat as required in that repository; every other red check there is optional. null removes the repository's override so it uses the hive-wide required_checks again. Repositories you do not name keep theirs; the hive-wide list is not changed.", "additionalProperties": map[string]any{"anyOf": []any{list, map[string]any{"type": "null"}}}}
}

// amRepoChecksApply sets or clears the named repositories' lists on top of
// before and returns every override after the change.
func amRepoChecksApply(before, raw any, projectRepos []string) (map[string][]string, error) {
	change, ok := raw.(map[string]any)
	if !ok || len(change) == 0 {
		return nil, fmt.Errorf("%s takes {\"owner/repo\": [\"check\", ...] | null}", amRepoChecksKey)
	}
	out := map[string][]string{}
	for repo, checks := range repoPathsValue(before) {
		out[repo] = checks
	}
	existingKey := func(repo string) (string, bool) {
		for k := range out {
			if strings.EqualFold(k, repo) {
				return k, true
			}
		}
		return "", false
	}
	touched := map[string]bool{}
	for _, key := range SortKeys(change) {
		repo := qualifyProjectRepo(strings.TrimSpace(key), projectRepos)
		watched := false
		for _, full := range projectRepos {
			if strings.EqualFold(full, repo) {
				repo, watched = full, true
			}
		}
		if !watched {
			return nil, fmt.Errorf("%s: %q is not a repository in project.repos", amRepoChecksKey, key)
		}
		if touched[strings.ToLower(repo)] {
			return nil, fmt.Errorf("%s names %s twice", amRepoChecksKey, repo)
		}
		touched[strings.ToLower(repo)] = true
		existing, has := existingKey(repo)
		if change[key] == nil {
			if !has {
				return nil, fmt.Errorf("%s: %s has no override to remove; it already uses the hive-wide required_checks", amRepoChecksKey, repo)
			}
			delete(out, existing)
			continue
		}
		list, err := stringListValue(change[key])
		if err != nil {
			return nil, fmt.Errorf("%s[%s] must be a list of check names or null", amRepoChecksKey, repo)
		}
		checks := make([]string, 0, len(list))
		seen := map[string]bool{}
		for _, c := range list {
			c = strings.TrimSpace(c)
			if c != "" && !seen[c] {
				seen[c] = true
				checks = append(checks, c)
			}
		}
		if len(checks) == 0 {
			return nil, fmt.Errorf("%s[%s] must list at least one check; send null to use the hive-wide required_checks", amRepoChecksKey, repo)
		}
		if has {
			repo = existing
		}
		out[repo] = checks
	}
	return out, nil
}

// amRepoChecksPatch is the body the endpoint takes: only the repositories
// whose list changes, null for one that goes back to the hive-wide list.
func amRepoChecksPatch(before, after map[string][]string) map[string]any {
	patch := map[string]any{}
	for repo, checks := range after {
		if b, ok := before[repo]; !ok || compactJSON(b) != compactJSON(checks) {
			patch[repo] = checks
		}
	}
	for repo := range before {
		if _, ok := after[repo]; !ok {
			patch[repo] = nil
		}
	}
	return patch
}

// amRepoChecksRows is one preview row per repository whose list changes.
func amRepoChecksRows(c amPlanned) []amRow {
	before := repoPathsValue(c.before)
	after := repoPathsValue(c.after)
	var rows []amRow
	for _, repo := range SortKeys(amRepoChecksPatch(before, after)) {
		row := amRow{field: amRepoChecksKey + "[" + repo + "]", before: "hive-wide required_checks", after: "hive-wide required_checks"}
		if b, ok := before[repo]; ok {
			row.before = b
		}
		if a, ok := after[repo]; ok {
			row.after = a
		}
		rows = append(rows, row)
	}
	return rows
}

// amRepoChecksWidening names every repository whose override is added or
// changed: there the merge sweeps treat any check not on the list as
// optional, so a pull request red only on such a check can merge. Removing
// an override is not widening.
func amRepoChecksWidening(before, after any) []string {
	was := repoPathsValue(before)
	now := repoPathsValue(after)
	var notes []string
	repos := make([]string, 0, len(now))
	for repo := range now {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		if b, ok := was[repo]; ok && compactJSON(b) == compactJSON(now[repo]) {
			continue
		}
		notes = append(notes, amRepoChecksKey+"["+repo+"] set to "+strings.Join(now[repo], ", ")+": in "+repo+" the merge sweeps treat every other red check as optional")
	}
	return notes
}
