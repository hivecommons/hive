package config

import (
	"fmt"
	"strings"
)

// IssueIntakeBinding is one notifications.discord.issue_intake entry: the
// channel whose messages file issues and the repository they go to
// (hivecommons/hive#25186).
type IssueIntakeBinding struct {
	// ChannelID is the Discord channel to watch. Required.
	ChannelID string `yaml:"channel_id" json:"channel_id"`
	// Repo is the target as "owner/repo", or a bare name under project.org.
	// Empty falls back to project.primary_repo; when that is empty too the
	// binding is a config error naming this key.
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// Labels is what each filed issue carries besides the hive's provenance
	// label. Empty falls back to project.issue_filter.require_labels so the
	// issue is admitted by the hive's own filter and picked up by the
	// scanner instead of sitting untouched.
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// ResolvedIssueIntakeBinding is an IssueIntakeBinding with its defaults
// applied, keyed by channel in Config.IssueIntakeBindings.
type ResolvedIssueIntakeBinding struct {
	Repo   string
	Labels []string
}

func issueIntakeKey(i int, field string) string {
	return fmt.Sprintf("notifications.discord.issue_intake[%d].%s", i, field)
}

// IssueIntakeBindings resolves notifications.discord.issue_intake into a
// channel-keyed map with the repo and label defaults applied. It returns the
// same errors validateIssueIntake does, so a caller that runs after Validate
// can ignore the error.
func (c *Config) IssueIntakeBindings() (map[string]ResolvedIssueIntakeBinding, error) {
	if c == nil || c.Notifications.Discord == nil || len(c.Notifications.Discord.IssueIntake) == 0 {
		return nil, nil
	}
	out := make(map[string]ResolvedIssueIntakeBinding, len(c.Notifications.Discord.IssueIntake))
	for i, b := range c.Notifications.Discord.IssueIntake {
		channel := strings.TrimSpace(b.ChannelID)
		if channel == "" {
			return nil, fmt.Errorf("%s is required", issueIntakeKey(i, "channel_id"))
		}
		if _, dup := out[channel]; dup {
			return nil, fmt.Errorf("%s: channel %q is bound more than once", issueIntakeKey(i, "channel_id"), channel)
		}
		repo := strings.TrimSpace(b.Repo)
		if repo == "" {
			repo = strings.TrimSpace(c.Project.PrimaryRepo)
			if repo == "" {
				return nil, fmt.Errorf("%s is required (project.primary_repo is not set, so there is no default)", issueIntakeKey(i, "repo"))
			}
		}
		repo = qualifyAgentRepo(c.Project.Org, repo)
		if !validReferenceRepoSlug(repo) {
			return nil, fmt.Errorf("%s: %q must be an \"owner/repo\" slug (or a bare name with project.org set)", issueIntakeKey(i, "repo"), b.Repo)
		}
		labels := trimNonEmptyStrings(b.Labels)
		if len(labels) == 0 {
			labels = trimNonEmptyStrings(c.Project.IssueFilter.RequireLabels)
		}
		out[channel] = ResolvedIssueIntakeBinding{Repo: repo, Labels: labels}
	}
	return out, nil
}

func trimNonEmptyStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// validateIssueIntake is the Validate hook for notifications.discord.issue_intake.
func (c *Config) validateIssueIntake() error {
	_, err := c.IssueIntakeBindings()
	return err
}
