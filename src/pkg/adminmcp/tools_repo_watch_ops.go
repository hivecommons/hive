package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const projectReposPath = "/api/config/governor/repos"
const upstreamWatchPath = "/api/config/upstream-watch"

func readProjectOrg(ctx context.Context, p Provider) (string, error) {
	if p == nil {
		return "", fmt.Errorf("project settings unavailable")
	}
	data, err := p.Read(ctx, ToolSettingsRead, map[string]any{"section": "project"})
	if err != nil {
		return "", err
	}
	m, ok := data.(map[string]any)
	if !ok {
		return "", fmt.Errorf("project settings returned no object")
	}
	org, ok := m["org"].(string)
	if !ok {
		return "", missingSetting("project", "org")
	}
	return org, nil
}

type projectReposOp struct{}

func (projectReposOp) Name() string { return "project.repos" }
func (projectReposOp) Description() string {
	return "Add or remove project repositories through PUT /api/config/governor/repos. Added repositories are checked for GitHub App access after confirmation. Owner only."
}
func (projectReposOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"add": map[string]any{"type": "array", "items": stringSchema()}, "remove": map[string]any{"type": "array", "items": stringSchema()}}, "additionalProperties": false}
}
func parseReposChange(args map[string]any) (listChange, error) {
	if err := rejectUnknownKeys(args, "project.repos", "add", "remove"); err != nil {
		return listChange{}, err
	}
	c, _, err := listChangeArg(map[string]any{"repos": args}, "repos", "project")
	return c, err
}
func (op projectReposOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := parseReposChange(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(op.Name(), op.Name(), projectReposPath, "project repositories"), nil
}
func (op projectReposOp) PreviewWithProvider(ctx context.Context, args map[string]any, p Provider) (WritePreview, error) {
	c, err := parseReposChange(args)
	if err != nil {
		return WritePreview{}, err
	}
	m, err := readGovernorSettings(ctx, p, "project repositories")
	if err != nil {
		return WritePreview{}, err
	}
	before, ok := stringsField(m, "repos")
	if !ok {
		return WritePreview{}, missingSetting("project repositories", "repos")
	}
	primary, ok := m["primaryRepo"].(string)
	if !ok {
		return WritePreview{}, missingSetting("project repositories", "primaryRepo")
	}
	org, err := readProjectOrg(ctx, p)
	if err != nil {
		return WritePreview{}, err
	}
	qualify := func(s string) string {
		if org != "" && !strings.Contains(s, "/") {
			return org + "/" + s
		}
		return s
	}
	for i := range c.add {
		c.add[i] = qualify(c.add[i])
	}
	for i := range c.remove {
		c.remove[i] = qualify(c.remove[i])
	}
	after, err := c.apply("project.repos", before, foldCase)
	if err != nil {
		return WritePreview{}, err
	}
	if len(after) == 0 {
		return WritePreview{}, fmt.Errorf("at least one repository is required")
	}
	if primary != "" && !containsFold(after, qualify(primary), foldCase) {
		return WritePreview{}, fmt.Errorf("cannot remove the primary repository; select another primary on the dashboard first")
	}
	if reflect.DeepEqual(before, after) {
		return WritePreview{}, fmt.Errorf("project.repos changes nothing")
	}
	fp, err := stateFingerprint(map[string]any{"repos": before, "primaryRepo": primary, "org": org})
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{Operation: op.Name(), Target: op.Name(), Summary: "Change project repositories", Request: WriteRequest{Method: http.MethodPut, Path: projectReposPath, Body: map[string]any{"repos": after}}, Effects: []string{fmt.Sprintf("Repositories: %v → %v", before, after), "Removing a repository also removes its upstream watch configuration. Added repositories are checked for GitHub App access on confirmation."}, WideningDisclosure: "Potential widening: added repositories become eligible for hive activity under the configured policies.", ConfirmationMessage: "Confirm changing project repositories.", StateFingerprint: fp}, nil
}
func (op projectReposOp) ConfirmGuard(ctx context.Context, args map[string]any, p Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, p))
}
func (projectReposOp) ConfirmPreflight(ctx context.Context, args map[string]any, client WriteClient) error {
	c, err := parseReposChange(args)
	if err != nil {
		return err
	}
	for _, repo := range c.add {
		if _, err := client.ExecuteWrite(ctx, WriteRequest{Method: http.MethodPost, Path: projectReposPath + "/check-access", Body: map[string]any{"repo": repo}}); err != nil {
			return fmt.Errorf("checking access to %s: %w", repo, err)
		}
	}
	return nil
}

type upstreamWatchOp struct{}
type watchRepoPatch struct {
	Upstream        *string   `json:"upstream"`
	Sources         *[]string `json:"sources"`
	Branch          *string   `json:"branch"`
	PRLabels        *[]string `json:"pr_labels"`
	MaxIssuesPerRun *int      `json:"max_issues_per_run"`
	Label           *string   `json:"label"`
	StartFrom       *string   `json:"start_from"`
	ExcludePaths    *[]string `json:"exclude_paths"`
	Candidates      *bool     `json:"candidates"`
	CandidatesSince *string   `json:"candidates_since"`
}
type watchPatch struct {
	Enabled  *bool                      `json:"enabled"`
	Interval *string                    `json:"interval"`
	Repos    map[string]*watchRepoPatch `json:"repos"`
}
type watchView struct {
	Enabled      bool     `json:"enabled"`
	Interval     string   `json:"interval"`
	ProjectRepos []string `json:"project_repos"`
	Repos        []struct {
		Repo   string                   `json:"repo"`
		Config config.UpstreamWatchRepo `json:"config"`
	} `json:"repos"`
}

func (upstreamWatchOp) Name() string { return "upstream_watch" }
func (upstreamWatchOp) Description() string {
	return "Change upstream watch through PUT /api/config/upstream-watch. Set enabled, interval, or repos keyed by project repository (upstream, sources, branch, pr_labels, max_issues_per_run, label, start_from, candidates, candidates_since); null removes an entry. Owner only."
}
func (upstreamWatchOp) InputSchema() map[string]any {
	str := stringSchema()
	arr := map[string]any{"type": "array", "items": str}
	repo := map[string]any{"type": "object", "properties": map[string]any{"upstream": str, "sources": arr, "branch": str, "pr_labels": arr, "max_issues_per_run": map[string]any{"type": "integer"}, "label": str, "start_from": str, "exclude_paths": arr, "candidates": map[string]any{"type": "boolean"}, "candidates_since": str}, "additionalProperties": false}
	return map[string]any{"type": "object", "properties": map[string]any{"enabled": map[string]any{"type": "boolean"}, "interval": str, "repos": map[string]any{"type": "object", "additionalProperties": map[string]any{"anyOf": []any{repo, map[string]any{"type": "null"}}}}}, "additionalProperties": false}
}
func parseWatch(args map[string]any) (watchPatch, error) {
	var patch watchPatch
	if err := rejectUnknownKeys(args, "upstream_watch", "enabled", "interval", "repos"); err != nil {
		return patch, err
	}
	if raw, ok := args["repos"]; ok {
		repos, ok := raw.(map[string]any)
		if !ok {
			return patch, fmt.Errorf("upstream_watch.repos must be an object")
		}
		for key, v := range repos {
			if strings.TrimSpace(key) == "" {
				return patch, fmt.Errorf("empty repository name")
			}
			if v != nil {
				entry, ok := v.(map[string]any)
				if !ok {
					return patch, fmt.Errorf("repository %s must be an object or null", key)
				}
				if err := rejectUnknownKeys(entry, "upstream_watch.repos["+key+"]", "upstream", "sources", "branch", "pr_labels", "max_issues_per_run", "label", "start_from", "exclude_paths", "candidates", "candidates_since"); err != nil {
					return patch, err
				}
				if len(entry) == 0 {
					return patch, fmt.Errorf("repository %s names no changes", key)
				}
			}
		}
	}
	data, err := json.Marshal(args)
	if err != nil {
		return patch, err
	}
	if err = json.Unmarshal(data, &patch); err != nil {
		return patch, fmt.Errorf("invalid upstream watch arguments: %w", err)
	}
	if patch.Enabled == nil && patch.Interval == nil && len(patch.Repos) == 0 {
		return patch, fmt.Errorf("upstream_watch names no changes")
	}
	return patch, nil
}
func (op upstreamWatchOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if _, err := parseWatch(args); err != nil {
		return WritePreview{}, err
	}
	return unreadSettingsPreview(op.Name(), op.Name(), upstreamWatchPath, "upstream watch"), nil
}
func (op upstreamWatchOp) PreviewWithProvider(ctx context.Context, args map[string]any, p Provider) (WritePreview, error) {
	patch, err := parseWatch(args)
	if err != nil {
		return WritePreview{}, err
	}
	if p == nil {
		return WritePreview{}, fmt.Errorf("settings unavailable")
	}
	raw, err := p.Read(ctx, ToolSettingsRead, map[string]any{"section": "upstream_watch"})
	if err != nil {
		return WritePreview{}, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return WritePreview{}, err
	}
	var view watchView
	if err = json.Unmarshal(b, &view); err != nil {
		return WritePreview{}, err
	}
	org, err := readProjectOrg(ctx, p)
	if err != nil {
		return WritePreview{}, err
	}
	state := config.UpstreamWatchConfig{Enabled: view.Enabled, Repos: map[string]config.UpstreamWatchRepo{}}
	if view.Interval != "" {
		state.Interval, err = time.ParseDuration(view.Interval)
		if err != nil {
			return WritePreview{}, err
		}
	}
	for _, row := range view.Repos {
		state.Repos[row.Repo] = row.Config
	}
	before := state
	before.Repos = make(map[string]config.UpstreamWatchRepo, len(state.Repos))
	for k, v := range state.Repos {
		before.Repos[k] = v
	}
	if patch.Enabled != nil {
		state.Enabled = *patch.Enabled
	}
	if patch.Interval != nil {
		if strings.TrimSpace(*patch.Interval) == "" {
			state.Interval = 0
		} else {
			state.Interval, err = time.ParseDuration(strings.TrimSpace(*patch.Interval))
			if err != nil {
				return WritePreview{}, fmt.Errorf("invalid interval: %w", err)
			}
		}
	}
	touched := make(map[string]bool, len(patch.Repos))
	for key, v := range patch.Repos {
		bare, _ := config.NormalizeRepoForOrg(org, strings.TrimSpace(key))
		folded := strings.ToLower(bare)
		if bare == "" || touched[folded] {
			return WritePreview{}, fmt.Errorf("repository %q is empty or named more than once", key)
		}
		touched[folded] = true
		existing := bare
		for k := range state.Repos {
			kb, _ := config.NormalizeRepoForOrg(org, k)
			if strings.EqualFold(kb, bare) {
				existing = k
				break
			}
		}
		if v == nil {
			delete(state.Repos, existing)
			continue
		}
		entry := state.Repos[existing]
		delete(state.Repos, existing)
		if v.Upstream != nil {
			entry.Upstream = strings.TrimSpace(*v.Upstream)
		}
		if v.Sources != nil {
			entry.Sources = cleanWatchList(*v.Sources)
		}
		if v.Branch != nil {
			entry.Branch = strings.TrimSpace(*v.Branch)
		}
		if v.PRLabels != nil {
			entry.PRLabels = cleanWatchList(*v.PRLabels)
		}
		if v.MaxIssuesPerRun != nil {
			entry.MaxIssuesPerRun = *v.MaxIssuesPerRun
		}
		if v.Label != nil {
			entry.Label = strings.TrimSpace(*v.Label)
		}
		if v.StartFrom != nil {
			entry.StartFrom = strings.TrimSpace(*v.StartFrom)
		}
		if v.ExcludePaths != nil {
			entry.ExcludePaths = cleanWatchList(*v.ExcludePaths)
		}
		if v.Candidates != nil {
			entry.Candidates = *v.Candidates
		}
		if v.CandidatesSince != nil {
			entry.CandidatesSince = strings.TrimSpace(*v.CandidatesSince)
		}
		state.Repos[bare] = entry
	}
	candidate := config.Config{UpstreamWatch: state}
	candidate.Project.Org = org
	candidate.Project.Repos = view.ProjectRepos
	if err := candidate.ValidateUpstreamWatch(); err != nil {
		return WritePreview{}, err
	}
	if reflect.DeepEqual(before, state) {
		return WritePreview{}, fmt.Errorf("upstream_watch changes nothing")
	}
	candidate.ApplyUpstreamWatchDefaults()
	state = candidate.UpstreamWatch
	fp, err := stateFingerprint(map[string]any{"watch": before, "project_repos": view.ProjectRepos, "org": org})
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{Operation: op.Name(), Target: op.Name(), Summary: "Change upstream watch", Request: WriteRequest{Method: http.MethodPut, Path: upstreamWatchPath, Body: args}, Effects: []string{fmt.Sprintf("Upstream watch before: %+v", before), fmt.Sprintf("Upstream watch after: %+v", state), "The watch can file issues for upstream changes when enabled.", "A repo with candidates on gets the upstream-candidate label and a comment on the fork's merged hive fix PRs the upstream still lacks; nothing is written to the upstream."}, WideningDisclosure: "Potential widening: this change can enable upstream polling, issue filing and labelling of fork PRs.", ConfirmationMessage: "Confirm changing upstream watch.", StateFingerprint: fp}, nil
}
func (op upstreamWatchOp) ConfirmGuard(ctx context.Context, args map[string]any, p Provider) (string, error) {
	return confirmGuardFingerprint(op.PreviewWithProvider(ctx, args, p))
}

func cleanWatchList(in []string) []string {
	var out []string
	for _, item := range in {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
