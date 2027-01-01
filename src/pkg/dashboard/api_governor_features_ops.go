package dashboard

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// featuresOpsBody is the part of the Features PUT that covers the operational
// hive.yaml blocks issues.*, jev.*, duplicate_sweep.*, policies.*, the
// turn.pr_follow_up / turn.reentrant knobs, good_first_issue.*, the
// governor claim-mirroring and rotation headroom-source keys,
// governor.ci's workflow-approval keys, and shared_ci_rerun.enabled. Every
// field is a pointer so an
// absent key leaves the config untouched. Durations travel as Go duration
// strings ("10m", "24h"); an empty string means the built-in default.
type featuresOpsBody struct {
	IssuesCloseOnMerge                 *bool   `json:"issuesCloseOnMerge"`
	IssuesCloseOnMergeInterval         *string `json:"issuesCloseOnMergeInterval"`
	IssuesCloseOnMergeBackfillInterval *string `json:"issuesCloseOnMergeBackfillInterval"`
	IssuesCloseOnMergeRecheck          *string `json:"issuesCloseOnMergeRecheck"`
	IssuesReporterConfirmation         *bool   `json:"issuesReporterConfirmation"`

	JevProvider  *string `json:"jevProvider"`
	JevModel     *string `json:"jevModel"`
	JevEndpoint  *string `json:"jevEndpoint"`
	JevAPIKeyEnv *string `json:"jevApiKeyEnv"`
	JevTimeout   *string `json:"jevTimeout"`

	DuplicateSweepEnabled       *bool `json:"duplicateSweepEnabled"`
	DuplicateSweepPostComments  *bool `json:"duplicateSweepPostComments"`
	DuplicateSweepMaxComments   *int  `json:"duplicateSweepMaxComments"`
	DuplicateSweepMaxPRsPerRepo *int  `json:"duplicateSweepMaxPRsPerRepo"`

	PoliciesRepo         *string `json:"policiesRepo"`
	PoliciesBranch       *string `json:"policiesBranch"`
	PoliciesPath         *string `json:"policiesPath"`
	PoliciesLocalDir     *string `json:"policiesLocalDir"`
	PoliciesPollInterval *string `json:"policiesPollInterval"`

	PRFollowUpMaxAge         *string `json:"prFollowUpMaxAge"`
	PRFollowUpResumeIDMaxAge *string `json:"prFollowUpResumeIdMaxAge"`
	PRFollowUpRetention      *string `json:"prFollowUpRetention"`

	ReentrantTurnEnabled                *bool `json:"reentrantTurnEnabled"`
	ReentrantTurnBackgroundFleetEnabled *bool `json:"reentrantTurnBackgroundFleetEnabled"`

	GoodFirstIssueEnabled     *bool   `json:"goodFirstIssueEnabled"`
	GoodFirstIssueInterval    *string `json:"goodFirstIssueInterval"`
	GoodFirstIssueMaxPerRepo  *int    `json:"goodFirstIssueMaxPerRepo"`
	GoodFirstIssueMaxPerSweep *int    `json:"goodFirstIssueMaxPerSweep"`
	GoodFirstIssueMinAge      *string `json:"goodFirstIssueMinAge"`
	// The scorer tuning knobs: 0 or empty means the gfi package default.
	GoodFirstIssueMinBodyChars     *int    `json:"goodFirstIssueMinBodyChars"`
	GoodFirstIssueMaxBodyChars     *int    `json:"goodFirstIssueMaxBodyChars"`
	GoodFirstIssueMaxPackages      *int    `json:"goodFirstIssueMaxPackages"`
	GoodFirstIssueMinScore         *int    `json:"goodFirstIssueMinScore"`
	GoodFirstIssueReselectCooldown *string `json:"goodFirstIssueReselectCooldown"`
	GoodFirstIssueDocsURL          *string `json:"goodFirstIssueDocsUrl"`
	GoodFirstIssueCommentTemplate  *string `json:"goodFirstIssueCommentTemplate"`

	// governor.claims GitHub mirroring and the stall gate. The claim hooks
	// and the escalation gate are wired at boot, so these apply after a
	// restart. Escalate: 0 means the default, negative turns the gate off.
	ClaimsComment             *bool `json:"claimsComment"`
	ClaimsLabel               *bool `json:"claimsLabel"`
	ClaimsEscalateAfterClaims *int  `json:"claimsEscalateAfterClaims"`
	// governor.claims.never_claim_labels as a comma-separated list. Blank
	// restores the default (epic); "none" turns the gate off. Applied live.
	ClaimsNeverClaimLabels *string `json:"claimsNeverClaimLabels"`
	// governor.claims.no_evidence_release_s as a duration ("45m"). Blank
	// restores the default (30m); "off" turns the rule off. Read on every
	// cleanup tick, so a saved change applies at once.
	ClaimsNoEvidenceRelease *string `json:"claimsNoEvidenceRelease"`
	// governor.claims.no_evidence_release_large_s, bounded the same way: the
	// window for an item whose assigned task wears size/l, size/xl or
	// size/xxl. Blank follows no_evidence_release_s; there is no "off" of its
	// own. Read on every cleanup tick, so a saved change applies at once.
	ClaimsNoEvidenceReleaseLarge *string `json:"claimsNoEvidenceReleaseLarge"`
	// governor.claims.idle_draft_release_s, spelled and bounded the same way.
	ClaimsIdleDraftRelease *string `json:"claimsIdleDraftRelease"`
	// governor.rotation.headroom_source: builtin (default) or ccleft. The
	// rotation manager builds its probers at boot, so this needs a restart.
	RotationHeadroomSource *string `json:"rotationHeadroomSource"`
	// governor.ci (hivecommons/hive#16603): whether the hive approves the
	// workflow runs GitHub holds behind "Approve and run" on trusted PR
	// heads, and which authors / triggering actors it trusts besides its
	// App and owner admissions, as a comma-separated list. Blank restores
	// the default (dependabot[bot], renovate[bot]); "none" stores an
	// explicit empty list. The approval sweep reads both every cycle.
	CIAutoApproveWorkflows      *bool   `json:"ciAutoApproveWorkflows"`
	CIAutoApproveWorkflowActors *string `json:"ciAutoApproveWorkflowActors"`
	// shared_ci_rerun.enabled: whether the shared-CI rerun sweep re-runs the
	// failed jobs of PRs a [shared-ci] incident held red once it is over, or
	// merges the base into the hive's own when a build-file fix closed it. A
	// hive whose App has no Actions write (an optional permission,
	// docs/github-app-setup.md) may turn it off to stop the attempts and
	// their notes. The sweep reads it every pass.
	SharedCIRerunEnabled *bool `json:"sharedCiRerunEnabled"`
	// consolidator.stack_prs.enabled: whether each enumeration recognizes
	// the open PRs a repository maintainer's stack PR carries (SHA
	// containment plus the Carries:/Stack: and Depends-on conventions) and
	// exposes the predicate the skip rules and the runner-shutdown CI
	// re-run read (hivecommons/hive#22620).
	ConsolidatorStackPRsEnabled *bool `json:"consolidatorStackPRsEnabled"`
}

// envVarNamePattern is the shape of a POSIX environment variable name.
// jev.api_key_env names the variable holding the key; it is never the key.
var envVarNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseSettingsDuration parses an optional Go duration. Empty means zero
// (the built-in default); negative durations are rejected.
func parseSettingsDuration(name, raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s must be empty (default) or a non-negative duration such as 10m or 24h", name)
	}
	return d, nil
}

// settingsDurationString renders a duration for the dialog; zero is empty so
// the control shows the default as its placeholder.
func settingsDurationString(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return d.String()
}

// prepare validates every field the request carried against cur and returns
// the mutation to apply. Nothing is changed when an error is returned.
func (b featuresOpsBody) prepare(cur *config.Config) (func(*config.Config), error) {
	var steps []func(*config.Config)

	for _, f := range []struct {
		raw  *string
		name string
		dst  func(*config.Config) *time.Duration
	}{
		{b.IssuesCloseOnMergeInterval, "issues close_on_merge_interval", func(c *config.Config) *time.Duration { return &c.Issues.CloseOnMergeInterval }},
		{b.IssuesCloseOnMergeBackfillInterval, "issues close_on_merge_backfill_interval", func(c *config.Config) *time.Duration { return &c.Issues.CloseOnMergeBackfillInterval }},
		{b.IssuesCloseOnMergeRecheck, "issues close_on_merge_recheck", func(c *config.Config) *time.Duration { return &c.Issues.CloseOnMergeRecheck }},
		{b.PoliciesPollInterval, "policies poll_interval", func(c *config.Config) *time.Duration { return &c.Policies.PollInterval }},
	} {
		if f.raw == nil {
			continue
		}
		d, err := parseSettingsDuration(f.name, *f.raw)
		if err != nil {
			return nil, err
		}
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = d })
	}
	if b.IssuesCloseOnMerge != nil {
		v := *b.IssuesCloseOnMerge
		steps = append(steps, func(c *config.Config) { c.Issues.CloseOnMerge = &v })
	}
	if b.IssuesReporterConfirmation != nil {
		v := *b.IssuesReporterConfirmation
		steps = append(steps, func(c *config.Config) { c.Issues.ReporterConfirmation = &v })
	}

	if b.JevProvider != nil || b.JevModel != nil || b.JevEndpoint != nil || b.JevAPIKeyEnv != nil || b.JevTimeout != nil {
		jev := cur.Jev
		if b.JevProvider != nil {
			jev.Provider = strings.ToLower(strings.TrimSpace(*b.JevProvider))
		}
		if b.JevModel != nil {
			jev.Model = strings.TrimSpace(*b.JevModel)
		}
		if b.JevEndpoint != nil {
			jev.Endpoint = strings.TrimSpace(*b.JevEndpoint)
		}
		if b.JevAPIKeyEnv != nil {
			name := strings.TrimSpace(*b.JevAPIKeyEnv)
			if name != "" && !envVarNamePattern.MatchString(name) {
				return nil, fmt.Errorf("jev api_key_env must be an environment variable name (letters, digits, underscore), not a key value")
			}
			jev.APIKeyEnv = name
		}
		if b.JevTimeout != nil {
			d, err := parseSettingsDuration("jev timeout", *b.JevTimeout)
			if err != nil {
				return nil, err
			}
			jev.Timeout = d
		}
		if err := jev.Validate(); err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Jev = jev })
	}

	for _, f := range []struct {
		v    *int
		name string
	}{
		{b.DuplicateSweepMaxComments, "max_comments"},
		{b.DuplicateSweepMaxPRsPerRepo, "max_prs_per_repo"},
	} {
		if f.v != nil && *f.v < 0 {
			return nil, fmt.Errorf("duplicate_sweep %s must be 0 (default) or greater", f.name)
		}
	}
	if b.DuplicateSweepEnabled != nil {
		v := *b.DuplicateSweepEnabled
		steps = append(steps, func(c *config.Config) { c.DuplicateSweep.Enabled = v })
	}
	if b.DuplicateSweepPostComments != nil {
		v := *b.DuplicateSweepPostComments
		steps = append(steps, func(c *config.Config) { c.DuplicateSweep.PostComments = v })
	}
	if b.DuplicateSweepMaxComments != nil {
		v := *b.DuplicateSweepMaxComments
		steps = append(steps, func(c *config.Config) { c.DuplicateSweep.MaxComments = v })
	}
	if b.DuplicateSweepMaxPRsPerRepo != nil {
		v := *b.DuplicateSweepMaxPRsPerRepo
		steps = append(steps, func(c *config.Config) { c.DuplicateSweep.MaxPRsPerRepo = v })
	}

	if b.PoliciesLocalDir != nil {
		dir := strings.TrimSpace(*b.PoliciesLocalDir)
		if dir != "" && (!filepath.IsAbs(dir) || filepath.Clean(dir) != dir) {
			return nil, fmt.Errorf("policies local_dir must be empty or a clean absolute path")
		}
		steps = append(steps, func(c *config.Config) { c.Policies.LocalDir = dir })
	}
	if b.PoliciesPath != nil {
		p := strings.TrimSpace(*b.PoliciesPath)
		if strings.HasPrefix(p, "/") || containsDotDotSegment(p) {
			return nil, fmt.Errorf("policies path must be a relative path inside the policy repo")
		}
		steps = append(steps, func(c *config.Config) { c.Policies.Path = p })
	}
	if b.PoliciesRepo != nil {
		v := strings.TrimSpace(*b.PoliciesRepo)
		if strings.ContainsAny(v, " \t\r\n") {
			return nil, fmt.Errorf("policies repo must not contain whitespace")
		}
		steps = append(steps, func(c *config.Config) { c.Policies.Repo = v })
	}
	if b.PoliciesBranch != nil {
		v := strings.TrimSpace(*b.PoliciesBranch)
		if strings.ContainsAny(v, " \t\r\n") || strings.HasPrefix(v, "-") {
			return nil, fmt.Errorf("policies branch must be a branch name")
		}
		steps = append(steps, func(c *config.Config) { c.Policies.Branch = v })
	}

	for _, f := range []struct {
		raw  *string
		name string
		dst  func(*config.Config) *string
	}{
		{b.PRFollowUpMaxAge, "turn pr_follow_up max_age", func(c *config.Config) *string { return &c.Turn.PRFollowUp.MaxAge }},
		{b.PRFollowUpResumeIDMaxAge, "turn pr_follow_up resume_id_max_age", func(c *config.Config) *string { return &c.Turn.PRFollowUp.ResumeIDMaxAge }},
		{b.PRFollowUpRetention, "turn pr_follow_up retention", func(c *config.Config) *string { return &c.Turn.PRFollowUp.Retention }},
	} {
		if f.raw == nil {
			continue
		}
		v := strings.TrimSpace(*f.raw)
		if v != "" {
			if d, err := time.ParseDuration(v); err != nil || d <= 0 {
				return nil, fmt.Errorf("%s must be empty (default) or a positive duration such as 24h", f.name)
			}
		}
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}
	if b.ReentrantTurnEnabled != nil {
		v := *b.ReentrantTurnEnabled
		steps = append(steps, func(c *config.Config) { c.Turn.Reentrant.Enabled = v })
	}
	if b.ReentrantTurnBackgroundFleetEnabled != nil {
		v := *b.ReentrantTurnBackgroundFleetEnabled
		steps = append(steps, func(c *config.Config) { c.Turn.Reentrant.BackgroundFleetEnabled = v })
	}

	if b.GoodFirstIssueEnabled != nil || b.GoodFirstIssueInterval != nil || b.GoodFirstIssueMaxPerRepo != nil ||
		b.GoodFirstIssueMaxPerSweep != nil || b.GoodFirstIssueMinAge != nil || b.GoodFirstIssueMinBodyChars != nil ||
		b.GoodFirstIssueMaxBodyChars != nil || b.GoodFirstIssueMaxPackages != nil || b.GoodFirstIssueMinScore != nil ||
		b.GoodFirstIssueReselectCooldown != nil || b.GoodFirstIssueDocsURL != nil || b.GoodFirstIssueCommentTemplate != nil {
		g := cur.GoodFirstIssue
		if b.GoodFirstIssueEnabled != nil {
			v := *b.GoodFirstIssueEnabled
			g.Enabled = &v
		}
		if b.GoodFirstIssueInterval != nil {
			d, err := parseSettingsDuration("good_first_issue interval", *b.GoodFirstIssueInterval)
			if err != nil {
				return nil, err
			}
			g.Interval = d
		}
		if b.GoodFirstIssueMinAge != nil {
			d, err := parseSettingsDuration("good_first_issue min_age", *b.GoodFirstIssueMinAge)
			if err != nil {
				return nil, err
			}
			g.MinAge = d
		}
		if b.GoodFirstIssueMaxPerRepo != nil {
			g.MaxPerRepo = *b.GoodFirstIssueMaxPerRepo
		}
		if b.GoodFirstIssueMaxPerSweep != nil {
			g.MaxPerSweep = *b.GoodFirstIssueMaxPerSweep
		}
		if b.GoodFirstIssueMinBodyChars != nil {
			g.MinBodyChars = *b.GoodFirstIssueMinBodyChars
		}
		if b.GoodFirstIssueMaxBodyChars != nil {
			g.MaxBodyChars = *b.GoodFirstIssueMaxBodyChars
		}
		if b.GoodFirstIssueMaxPackages != nil {
			g.MaxPackages = *b.GoodFirstIssueMaxPackages
		}
		if b.GoodFirstIssueMinScore != nil {
			g.MinScore = *b.GoodFirstIssueMinScore
		}
		if b.GoodFirstIssueReselectCooldown != nil {
			d, err := parseSettingsDuration("good_first_issue reselect_cooldown", *b.GoodFirstIssueReselectCooldown)
			if err != nil {
				return nil, err
			}
			g.ReselectCooldown = d
		}
		if b.GoodFirstIssueDocsURL != nil {
			v := strings.TrimSpace(*b.GoodFirstIssueDocsURL)
			if v != "" {
				u, err := url.Parse(v)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
					return nil, fmt.Errorf("good_first_issue docs_url must be empty (default) or an absolute http(s) URL")
				}
			}
			g.DocsURL = v
		}
		if b.GoodFirstIssueCommentTemplate != nil {
			// Whitespace-only means the built-in template; otherwise the text is
			// kept verbatim because Markdown is whitespace-sensitive.
			v := *b.GoodFirstIssueCommentTemplate
			if strings.TrimSpace(v) == "" {
				v = ""
			}
			g.CommentTemplate = v
		}
		if err := config.ValidateGoodFirstIssue(g); err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.GoodFirstIssue = g })
	}

	if b.ClaimsComment != nil {
		v := *b.ClaimsComment
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.Comment = &v })
	}
	if b.ClaimsLabel != nil {
		v := *b.ClaimsLabel
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.Label = &v })
	}
	if b.ClaimsEscalateAfterClaims != nil {
		v := *b.ClaimsEscalateAfterClaims
		if v < 0 {
			v = -1
		}
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.EscalateAfterClaims = v })
	}
	if b.ClaimsNeverClaimLabels != nil {
		v := parseNeverClaimLabelsInput(*b.ClaimsNeverClaimLabels)
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.NeverClaimLabels = v })
	}
	if b.ClaimsNoEvidenceRelease != nil {
		v, err := parseNoEvidenceReleaseInput(*b.ClaimsNoEvidenceRelease)
		if err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.NoEvidenceReleaseS = v })
	}
	if b.ClaimsNoEvidenceReleaseLarge != nil {
		v, err := parseNoEvidenceLargeReleaseInput(*b.ClaimsNoEvidenceReleaseLarge)
		if err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.NoEvidenceReleaseLargeS = v })
	}
	if b.ClaimsIdleDraftRelease != nil {
		v, err := parseClaimReleaseInput("idle_draft_release_s", *b.ClaimsIdleDraftRelease)
		if err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Governor.Claims.IdleDraftReleaseS = v })
	}
	if b.RotationHeadroomSource != nil {
		v := strings.ToLower(strings.TrimSpace(*b.RotationHeadroomSource))
		switch v {
		case "", config.RotationHeadroomSourceBuiltin:
			v = ""
		case config.RotationHeadroomSourceCCLeft:
		default:
			return nil, fmt.Errorf("rotation headroom_source must be %s or %s", config.RotationHeadroomSourceBuiltin, config.RotationHeadroomSourceCCLeft)
		}
		steps = append(steps, func(c *config.Config) { c.Governor.Rotation.HeadroomSource = v })
	}
	if b.CIAutoApproveWorkflows != nil {
		v := *b.CIAutoApproveWorkflows
		steps = append(steps, func(c *config.Config) { c.Governor.CI.AutoApproveWorkflows = &v })
	}
	if b.CIAutoApproveWorkflowActors != nil {
		v := parseNeverClaimLabelsInput(*b.CIAutoApproveWorkflowActors)
		for _, actor := range v {
			if strings.ContainsAny(actor, " \t") {
				return nil, fmt.Errorf("governor ci auto_approve_workflow_actors: %q is not a GitHub login", actor)
			}
		}
		steps = append(steps, func(c *config.Config) {
			if v == nil {
				c.Governor.CI.AutoApproveWorkflowActors = nil
				return
			}
			c.Governor.CI.AutoApproveWorkflowActors = &v
		})
	}
	if b.SharedCIRerunEnabled != nil {
		v := *b.SharedCIRerunEnabled
		steps = append(steps, func(c *config.Config) { c.SharedCIRerun.Enabled = &v })
	}
	if b.ConsolidatorStackPRsEnabled != nil {
		v := *b.ConsolidatorStackPRsEnabled
		steps = append(steps, func(c *config.Config) { c.Consolidator.StackPRs.Enabled = &v })
	}

	return func(c *config.Config) {
		for _, step := range steps {
			step(c)
		}
	}, nil
}

func containsDotDotSegment(p string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// featuresOpsResponse is the GET side of featuresOpsBody. Booleans with a
// nil-means-default config field are reported as their effective value, and
// each *Defaults map carries what an empty or zero field falls back to so
// the dialog can show it as a placeholder. Only the Jev key's variable NAME
// is returned, never its value.
func featuresOpsResponse(cfg *config.Config) map[string]interface{} {
	jevDefaults := config.JevConfig{Provider: cfg.Jev.Provider}
	return map[string]interface{}{
		"claimsComment":                cfg.Governor.Claims.CommentEnabled(),
		"claimsLabel":                  cfg.Governor.Claims.LabelEnabled(),
		"claimsEscalateAfterClaims":    cfg.Governor.Claims.EscalateAfterClaims,
		"claimsEscalateAfterDefault":   config.DefaultClaimEscalateAfter,
		"claimsNeverClaimLabels":       strings.Join(cfg.Governor.Claims.NeverClaimLabels, ", "),
		"claimsNeverClaimDefault":      strings.Join(claims.DefaultNeverClaimLabels, ", "),
		"claimsNoEvidenceRelease":      noEvidenceReleaseResponse(cfg.Governor.Claims),
		"claimsNoEvidenceReleaseLarge": noEvidenceLargeReleaseResponse(cfg.Governor.Claims.NoEvidenceReleaseLargeS),
		"claimsIdleDraftRelease":       claimReleaseResponse(cfg.Governor.Claims.IdleDraftReleaseS),
		"claimsIdleDraftDefault":       config.DefaultClaimIdleDraftRelease.String(),
		"claimsNoEvidenceDefault":      config.DefaultClaimNoEvidenceRelease.String(),
		"rotationHeadroomSource":       cfg.Governor.Rotation.EffectiveHeadroomSource(),
		"rotationHeadroomSourceValues": []string{config.RotationHeadroomSourceBuiltin, config.RotationHeadroomSourceCCLeft},
		"ciAutoApproveWorkflows":       cfg.Governor.CI.AutoApproveWorkflowsEnabled(),
		"ciAutoApproveWorkflowActors":  ciAutoApproveActorsResponse(cfg.Governor.CI),
		"ciAutoApproveActorsDefault":   strings.Join(config.DefaultAutoApproveWorkflowActors, ", "),
		"sharedCiRerunEnabled":         cfg.SharedCIRerun.IsEnabled(),
		"consolidatorStackPRsEnabled":  cfg.Consolidator.StackPRs.IsEnabled(),

		"issuesCloseOnMerge":                 cfg.Issues.CloseOnMergeEnabled(),
		"issuesCloseOnMergeInterval":         settingsDurationString(cfg.Issues.CloseOnMergeInterval),
		"issuesCloseOnMergeBackfillInterval": settingsDurationString(cfg.Issues.CloseOnMergeBackfillInterval),
		"issuesCloseOnMergeRecheck":          settingsDurationString(cfg.Issues.CloseOnMergeRecheck),
		"issuesReporterConfirmation":         cfg.Issues.ReporterConfirmationEnabled(),
		"issuesDefaults": map[string]string{
			"issuesCloseOnMergeInterval":         config.DefaultCloseOnMergeInterval.String(),
			"issuesCloseOnMergeBackfillInterval": config.DefaultCloseOnMergeBackfillInterval.String(),
			"issuesCloseOnMergeRecheck":          config.DefaultCloseOnMergeRecheck.String(),
		},

		"jevProvider":  cfg.Jev.Provider,
		"jevModel":     cfg.Jev.Model,
		"jevEndpoint":  cfg.Jev.Endpoint,
		"jevApiKeyEnv": cfg.Jev.APIKeyEnv,
		"jevTimeout":   settingsDurationString(cfg.Jev.Timeout),
		"jevProviders": []string{config.JevProviderOpenRouter, config.JevProviderTypeSafe},
		"jevDefaults": map[string]string{
			"jevProvider":  jevDefaults.EffectiveProvider(),
			"jevModel":     jevDefaults.EffectiveModel(),
			"jevEndpoint":  jevDefaults.EffectiveEndpoint(),
			"jevApiKeyEnv": jevDefaults.EffectiveAPIKeyEnv(),
			"jevTimeout":   jevDefaults.EffectiveTimeout().String(),
		},

		"duplicateSweepEnabled":       cfg.DuplicateSweep.Enabled,
		"duplicateSweepPostComments":  cfg.DuplicateSweep.PostComments,
		"duplicateSweepMaxComments":   cfg.DuplicateSweep.MaxComments,
		"duplicateSweepMaxPRsPerRepo": cfg.DuplicateSweep.MaxPRsPerRepo,
		"duplicateSweepDefaults": map[string]int{
			"duplicateSweepMaxComments":   github.DefaultDuplicateSweepMaxComments,
			"duplicateSweepMaxPRsPerRepo": github.DefaultDuplicateSweepMaxPRsPerRepo,
		},

		"policiesRepo":         cfg.Policies.Repo,
		"policiesBranch":       cfg.Policies.Branch,
		"policiesPath":         cfg.Policies.Path,
		"policiesLocalDir":     cfg.Policies.LocalDir,
		"policiesPollInterval": settingsDurationString(cfg.Policies.PollInterval),

		"prFollowUpMaxAge":         cfg.Turn.PRFollowUp.MaxAge,
		"prFollowUpResumeIdMaxAge": cfg.Turn.PRFollowUp.ResumeIDMaxAge,
		"prFollowUpRetention":      cfg.Turn.PRFollowUp.Retention,
		"prFollowUpDefaults": map[string]string{
			"prFollowUpMaxAge":         config.DefaultPRFollowUpMaxAge.String(),
			"prFollowUpResumeIdMaxAge": config.DefaultPRFollowUpResumeIDMaxAge.String(),
			"prFollowUpRetention":      config.DefaultPRFollowUpRetention.String(),
		},

		"reentrantTurnEnabled":                cfg.Turn.Reentrant.Enabled,
		"reentrantTurnBackgroundFleetEnabled": cfg.Turn.Reentrant.BackgroundFleetEnabled,

		"goodFirstIssueEnabled":     cfg.GoodFirstIssue.IsEnabled(),
		"goodFirstIssueInterval":    settingsDurationString(cfg.GoodFirstIssue.Interval),
		"goodFirstIssueMaxPerRepo":  cfg.GoodFirstIssue.MaxPerRepo,
		"goodFirstIssueMaxPerSweep": cfg.GoodFirstIssue.MaxPerSweep,
		"goodFirstIssueMinAge":      settingsDurationString(cfg.GoodFirstIssue.MinAge),

		"goodFirstIssueMinBodyChars":     cfg.GoodFirstIssue.MinBodyChars,
		"goodFirstIssueMaxBodyChars":     cfg.GoodFirstIssue.MaxBodyChars,
		"goodFirstIssueMaxPackages":      cfg.GoodFirstIssue.MaxPackages,
		"goodFirstIssueMinScore":         cfg.GoodFirstIssue.MinScore,
		"goodFirstIssueReselectCooldown": settingsDurationString(cfg.GoodFirstIssue.ReselectCooldown),
		"goodFirstIssueDocsUrl":          cfg.GoodFirstIssue.DocsURL,
		"goodFirstIssueCommentTemplate":  cfg.GoodFirstIssue.CommentTemplate,
		"goodFirstIssueDefaults": map[string]string{
			"goodFirstIssueInterval":         config.DefaultGoodFirstIssueInterval.String(),
			"goodFirstIssueMaxPerRepo":       strconv.Itoa(config.DefaultGoodFirstIssueMaxPerRepo),
			"goodFirstIssueMaxPerSweep":      strconv.Itoa(config.DefaultGoodFirstIssueMaxPerSweep),
			"goodFirstIssueMinAge":           config.DefaultGoodFirstIssueMinAge.String(),
			"goodFirstIssueMinBodyChars":     strconv.Itoa(config.DefaultGoodFirstIssueMinBodyChars),
			"goodFirstIssueMaxBodyChars":     strconv.Itoa(config.DefaultGoodFirstIssueMaxBodyChars),
			"goodFirstIssueMaxPackages":      strconv.Itoa(config.DefaultGoodFirstIssueMaxPackages),
			"goodFirstIssueMinScore":         strconv.Itoa(config.DefaultGoodFirstIssueMinScore),
			"goodFirstIssueReselectCooldown": config.DefaultGoodFirstIssueReselectCooldown.String(),
			"goodFirstIssueDocsUrl":          config.DefaultGoodFirstIssueDocsBase,
		},
	}
}

// neverClaimLabelsOff is the Settings-dialog spelling of an explicit empty
// governor.claims.never_claim_labels list (blank means "use the default").
const neverClaimLabelsOff = "none"

func parseNeverClaimLabelsInput(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.EqualFold(raw, neverClaimLabelsOff) {
		return []string{}
	}
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// noEvidenceReleaseOff is the Settings-dialog spelling of a negative
// governor.claims.no_evidence_release_s: the rule is off.
const noEvidenceReleaseOff = "off"

// Bounds for a window set from the dialog. Below the minimum a relay loses
// its claim before it can push anything.
const (
	minNoEvidenceRelease = 5 * time.Minute
	maxNoEvidenceRelease = 24 * time.Hour
)

// parseNoEvidenceReleaseInput turns the dialog's spelling into
// governor.claims.no_evidence_release_s: blank is 0 (the default), "off" is
// -1 (the rule is off), anything else a duration within the bounds.
func parseNoEvidenceReleaseInput(raw string) (int, error) {
	return parseClaimReleaseInput("no_evidence_release_s", raw)
}

// parseNoEvidenceLargeReleaseInput turns the dialog's spelling into
// governor.claims.no_evidence_release_large_s: blank is 0 (follow
// no_evidence_release_s), anything else a duration within the bounds. The
// large override has no "off" of its own — blank is its off, and turning the
// whole rule off belongs to no_evidence_release_s.
func parseNoEvidenceLargeReleaseInput(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, noEvidenceReleaseOff) {
		return 0, fmt.Errorf("claims no_evidence_release_large_s has no %q: leave it blank to follow no_evidence_release_s, and set %q there to turn the rule off", noEvidenceReleaseOff, noEvidenceReleaseOff)
	}
	d, err := parseSettingsDuration("claims no_evidence_release_large_s", raw)
	if err != nil {
		return 0, err
	}
	if d != 0 && (d < minNoEvidenceRelease || d > maxNoEvidenceRelease) {
		return 0, fmt.Errorf("claims no_evidence_release_large_s must be empty (follow no_evidence_release_s) or between %s and %s", minNoEvidenceRelease, maxNoEvidenceRelease)
	}
	return int(d / time.Second), nil
}

// parseClaimReleaseInput is that for either of the claim release windows.
func parseClaimReleaseInput(key, raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, noEvidenceReleaseOff) {
		return -1, nil
	}
	d, err := parseSettingsDuration("claims "+key, raw)
	if err != nil {
		return 0, err
	}
	if d != 0 && (d < minNoEvidenceRelease || d > maxNoEvidenceRelease) {
		return 0, fmt.Errorf("claims %s must be empty (default), %q, or between %s and %s", key, noEvidenceReleaseOff, minNoEvidenceRelease, maxNoEvidenceRelease)
	}
	return int(d / time.Second), nil
}

// noEvidenceReleaseResponse is the reverse: blank when unset, "off" when the
// rule is off, otherwise the duration.
func noEvidenceReleaseResponse(c config.ClaimsConfig) string {
	return claimReleaseResponse(c.NoEvidenceReleaseS)
}

// noEvidenceLargeReleaseResponse is blank when the large override is unset
// (it follows no_evidence_release_s), otherwise the duration.
func noEvidenceLargeReleaseResponse(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return settingsDurationString(time.Duration(seconds) * time.Second)
}

func claimReleaseResponse(seconds int) string {
	if seconds < 0 {
		return noEvidenceReleaseOff
	}
	return settingsDurationString(time.Duration(seconds) * time.Second)
}

// ciAutoApproveActorsResponse is governor.ci.auto_approve_workflow_actors in
// the Settings dialog's spelling: blank when unset (the default applies),
// "none" for an explicit empty list, otherwise the comma-separated logins.
func ciAutoApproveActorsResponse(ci config.GovernorCIConfig) string {
	if ci.AutoApproveWorkflowActors == nil {
		return ""
	}
	if len(*ci.AutoApproveWorkflowActors) == 0 {
		return neverClaimLabelsOff
	}
	return strings.Join(*ci.AutoApproveWorkflowActors, ", ")
}
