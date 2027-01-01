package dashboard

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// maxDisplayNameLen is the maximum length for agent display names.
	maxDisplayNameLen = 64
	// maxDescriptionLen is the maximum length for agent descriptions.
	maxDescriptionLen = 2000
	// maxEmojiLen is the maximum length for emoji fields (single emoji + variation selectors).
	maxEmojiLen = 4
	// maxSortOrder is the upper bound for agent sort order.
	maxSortOrder = 999
	// minStaleTimeout is the minimum non-zero stale timeout in seconds.
	minStaleTimeout = 60
	// maxStaleTimeout is the maximum stale timeout in seconds (24 hours).
	maxStaleTimeout = 86400

	// minBudgetPeriodDays is the minimum budget period in days.
	minBudgetPeriodDays = 1
	// maxBudgetPeriodDays is the maximum budget period in days.
	maxBudgetPeriodDays = 365
	// minCriticalPct is the minimum critical budget percentage.
	minCriticalPct = 1
	// maxCriticalPct is the maximum critical budget percentage.
	maxCriticalPct = 100

	// minLoggingMaxSizeMB is the minimum log file size in MB.
	minLoggingMaxSizeMB = 1
	// maxLoggingMaxSizeMB is the maximum log file size in MB.
	maxLoggingMaxSizeMB = 1000
	// minLoggingMaxAgeDays is the minimum log retention in days.
	minLoggingMaxAgeDays = 1
	// maxLoggingMaxAgeDays is the maximum log retention in days.
	maxLoggingMaxAgeDays = 365

	// requiredLoggingDirPrefix is the required prefix for logging directories.
	requiredLoggingDirPrefix = "/data/"
)

var (
	// colorPattern matches valid 3-digit or 6-digit hex color codes.
	colorPattern = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	// displayNamePattern matches alphanumeric characters, spaces, hyphens, and underscores.
	displayNamePattern = regexp.MustCompile(`^[a-zA-Z0-9 _-]+$`)
	// kickTemplatePattern matches valid kick template filenames.
	kickTemplatePattern = regexp.MustCompile(`^[a-zA-Z0-9_.\-]+\.md$`)
	// shellOperatorPattern matches dangerous shell operators in commands.
	shellOperatorPattern = regexp.MustCompile(`[;|<>` + "`" + `]|\$\(|&&|\|\|`)
)

// knownRoles is the set of valid agent roles.
var knownRoles = map[string]bool{
	"guide":         true,
	"scanner":       true,
	"supervisor":    true,
	"quality":       true,
	"ci-maintainer": true,
	"sec-check":     true,
	"telemetry":     true,
	"operations":    true,
	"architect":     true,
	"strategist":    true,
	"experimenter":  true,
	"outreach":      true,
	"brainstorm":    true,
	"redteam":       true,
	"reviewer":      true,
	"worker":        true,
	// hive-doctor is a first-class role (hivecommons/hive#24939): a
	// contributor's ClankeR can claim it to diagnose this hive on the
	// contributor's behalf. It is registered here so an operator can create or
	// edit an agent carrying the role from the dashboard's role field.
	"hive-doctor": true,
}

// validBeadRoles is the set of valid bead roles.
var validBeadRoles = map[string]bool{
	"worker":     true,
	"supervisor": true,
}

// validRestartStrategies is the set of valid restart strategies.
var validRestartStrategies = map[string]bool{
	"":          true,
	"immediate": true,
}

// containsHTMLTags returns true if the string contains HTML/XML tags.
func containsHTMLTags(s string) bool {
	return htmlTagPattern.MatchString(s)
}

// validateAgentGeneralInput validates all fields in an agent general config
// update request. replicaCap is the resolved fleet replica cap
// (Config.MaxAgentReplicasCap) the replicas bound is checked against.
// Returns nil if all fields are valid, or an error describing
// the first invalid field found.
func validateAgentGeneralInput(body map[string]interface{}, replicaCap int) error {
	if v, ok := body["displayName"]; ok {
		if s, ok := v.(string); ok {
			if err := validateDisplayName(s); err != nil {
				return err
			}
		}
	}
	if v, ok := body["description"]; ok {
		if s, ok := v.(string); ok {
			if err := validateDescription(s); err != nil {
				return err
			}
		}
	}
	if v, ok := body["bobSessionLabel"]; ok {
		if s, ok := v.(string); ok {
			if err := config.ValidateBobSessionLabel("bob.session_label", strings.TrimSpace(s)); err != nil {
				return err
			}
		}
	}
	if v, ok := body["emoji"]; ok {
		if s, ok := v.(string); ok {
			if utf8.RuneCountInString(s) > maxEmojiLen {
				return fmt.Errorf("emoji must be at most %d characters", maxEmojiLen)
			}
		}
	}
	if v, ok := body["color"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if !colorPattern.MatchString(s) {
				return fmt.Errorf("color must be a valid hex color (e.g. #FF5733)")
			}
		}
	}
	if v, ok := body["role"]; ok {
		if s, ok := v.(string); ok {
			// One spelling means one thing: the stored role is normalized, so
			// validation reads the same form the lane, the swarm and the token
			// tier compare against.
			role := config.NormalizeRole(s)
			if role == "" {
				return fmt.Errorf("role must not be empty")
			}
			if !knownRoles[role] {
				return fmt.Errorf("role must be one of: %s", knownRolesList())
			}
		}
	}
	if v, ok := body["launchCmd"]; ok {
		if s, ok := v.(string); ok {
			if err := validateLaunchCmd(s); err != nil {
				return err
			}
		}
	}
	if v, ok := body["kickTemplate"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if !kickTemplatePattern.MatchString(s) {
				return fmt.Errorf("kickTemplate must match pattern: alphanumeric/underscore/dot/hyphen ending in .md")
			}
		}
	}
	// repos: the agent's repository scope (#6204). An empty list is meaningful
	// (it clears the scope, returning the agent to hive-wide); a list of blanks
	// is not — it would read as "scoped" while matching nothing, quietly
	// leaving the agent with no repos to work.
	if v, ok := body["repos"]; ok {
		arr, ok := v.([]interface{})
		if !ok {
			return fmt.Errorf("repos must be an array of repository names")
		}
		named := 0
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				return fmt.Errorf("repos entries must be strings")
			}
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if err := validateAgentRepoRef(s); err != nil {
				return err
			}
			named++
		}
		if len(arr) > 0 && named == 0 {
			return fmt.Errorf("repos was given but names no repository — send [] to clear the scope instead")
		}
	}
	if v, ok := body["beadRole"]; ok {
		if s, ok := v.(string); ok && s != "" {
			if !validBeadRoles[s] {
				return fmt.Errorf("beadRole must be \"worker\" or \"supervisor\"")
			}
		}
	}
	if v, ok := body["restartStrategy"]; ok {
		if s, ok := v.(string); ok {
			if !validRestartStrategies[s] {
				return fmt.Errorf("restartStrategy must be empty or \"immediate\"")
			}
		}
	}
	if v, ok := body["sortOrder"]; ok {
		if f, ok := v.(float64); ok {
			n := int(f)
			if n < 0 || n > maxSortOrder {
				return fmt.Errorf("sortOrder must be between 0 and %d", maxSortOrder)
			}
		}
	}
	if v, ok := body["replicas"]; ok {
		if f, ok := v.(float64); ok {
			n := int(f)
			if n < 1 || n > replicaCap {
				return fmt.Errorf("replicas must be between 1 and %d", replicaCap)
			}
		}
	}
	if v, ok := body["staleTimeout"]; ok {
		if f, ok := v.(float64); ok {
			n := int(f)
			if n != 0 && (n < minStaleTimeout || n > maxStaleTimeout) {
				return fmt.Errorf("staleTimeout must be 0 (disabled) or between %d and %d seconds", minStaleTimeout, maxStaleTimeout)
			}
		}
	}
	if v, ok := body["continuousCooldown"]; ok {
		f, isNumber := bodyNumber(v)
		if !isNumber || f <= 0 {
			return fmt.Errorf("continuousCooldown must be positive seconds")
		}
	}
	if v, ok := body["continuousBudgetPct"]; ok {
		f, isNumber := bodyNumber(v)
		if n := int(f); !isNumber || n < 1 || n > 100 {
			return fmt.Errorf("continuousBudgetPct must be between 1 and 100")
		}
	}
	return nil
}

func validateDisplayName(s string) error {
	if len(s) > maxDisplayNameLen {
		return fmt.Errorf("displayName must be at most %d characters", maxDisplayNameLen)
	}
	if s != "" && !displayNamePattern.MatchString(s) {
		return fmt.Errorf("displayName must contain only alphanumeric characters, spaces, hyphens, and underscores")
	}
	if containsHTMLTags(s) {
		return fmt.Errorf("displayName must not contain HTML tags")
	}
	return nil
}

func validateDescription(s string) error {
	if len(s) > maxDescriptionLen {
		return fmt.Errorf("description must be at most %d characters", maxDescriptionLen)
	}
	if containsHTMLTags(s) {
		return fmt.Errorf("description must not contain HTML tags")
	}
	return nil
}

func validateLaunchCmd(s string) error {
	if shellOperatorPattern.MatchString(s) {
		return fmt.Errorf("launchCmd must not contain shell operators (;, &&, ||, |, `, $())")
	}
	return nil
}

// validateGovernorThresholds validates that threshold values are non-negative
// and that quiet <= busy <= surge ordering is maintained when all three are present.
func validateGovernorThresholds(body map[string]int) error {
	for name, val := range body {
		if val < 0 {
			return fmt.Errorf("threshold %q must be >= 0, got %d", name, val)
		}
	}
	// Check ordering if multiple thresholds are provided
	quiet, qOk := body["quiet"]
	busy, bOk := body["busy"]
	surge, sOk := body["surge"]

	if qOk && bOk && quiet > busy {
		return fmt.Errorf("quiet threshold (%d) must be <= busy threshold (%d)", quiet, busy)
	}
	if bOk && sOk && busy > surge {
		return fmt.Errorf("busy threshold (%d) must be <= surge threshold (%d)", busy, surge)
	}
	if qOk && sOk && quiet > surge {
		return fmt.Errorf("quiet threshold (%d) must be <= surge threshold (%d)", quiet, surge)
	}
	return nil
}

// governorThresholdModes are the modes whose thresholds form the
// quiet <= busy <= surge ladder (idle has no threshold).
var governorThresholdModes = []string{"quiet", "busy", "surge"}

// governorThresholdLadder returns the thresholds a request would leave in
// force: the supplied values, plus the stored value of every ladder mode the
// request did not mention. Validating only what was supplied let a one-field
// update (busy alone, above the stored surge) invert the ladder unnoticed. A
// threshold of 0, supplied or stored, means "unset, use the scaled default";
// it is left out, so it is never compared against an absolute value.
func governorThresholdLadder(body map[string]int, stored map[string]config.ModeConfig) map[string]int {
	ladder := make(map[string]int, len(governorThresholdModes))
	for _, name := range governorThresholdModes {
		if val, supplied := body[name]; supplied {
			if val > 0 {
				ladder[name] = val
			}
			continue
		}
		if mode, ok := stored[name]; ok && mode.Threshold > 0 {
			ladder[name] = mode.Threshold
		}
	}
	return ladder
}

// validateGovernorBudget validates budget configuration values.
//
// The #5508 sanity floor is deliberately NOT applied here. This signature
// receives EFFECTIVE values (supplied fields merged over stored ones), so it
// cannot tell a number the operator just typed from one already in the config.
// The floor must only judge what a request actually SUPPLIED — see
// validateSuppliedBudgetFloor, called from handleGovernorBudget.
func validateGovernorBudget(totalTokens int64, usd float64, coinBudget float64, periodDays, criticalPct int) error {
	if totalTokens < 0 {
		return fmt.Errorf("totalTokens must be >= 0")
	}
	if usd < 0 {
		return fmt.Errorf("usd must be >= 0")
	}
	if coinBudget < 0 {
		return fmt.Errorf("coinBudget must be >= 0")
	}
	if periodDays < minBudgetPeriodDays || periodDays > maxBudgetPeriodDays {
		return fmt.Errorf("periodDays must be between %d and %d", minBudgetPeriodDays, maxBudgetPeriodDays)
	}
	if criticalPct < minCriticalPct || criticalPct > maxCriticalPct {
		return fmt.Errorf("criticalPct must be between %d and %d", minCriticalPct, maxCriticalPct)
	}
	return nil
}

// validateSuppliedBudgetFloor rejects a below-floor token limit that this
// request actually supplied (#5508). nil means the field was absent, which is
// always allowed.
//
// Judging only the SUPPLIED value matters for the three live spokes already
// storing below-floor limits. If the floor were applied to the effective value
// instead, every budget PUT from those hives would 400 — the operator could
// not adjust period_days, and even an empty {} payload would be refused —
// locking them out of the very screen they need to fix the limit. Refusing a
// number the operator just typed is the guard; refusing one already persisted
// is collateral damage.
//
// This is the SAVE path, and it REJECTS. That is deliberately stricter than
// config load, which only WARNS: here a human is present to read the message
// and correct the number, so refusing costs one re-submit. On load there is
// nobody to tell, and refusing would stop a running hive from booting. Do not
// unify the two — see the comment in config.applyDefaults.
func validateSuppliedBudgetFloor(totalTokens *int64) error {
	if totalTokens == nil {
		return nil
	}
	if msg := config.SuggestBudgetUnitMistake(*totalTokens); msg != "" {
		return fmt.Errorf("%s (use 0 to disable budget tracking)", msg)
	}
	return nil
}

// validateNotificationURL validates that a notification URL is either empty
// or starts with https:// and doesn't target internal/private addresses.
func validateNotificationURL(rawURL, fieldName string) error {
	if rawURL == "" {
		return nil
	}
	if strings.HasPrefix(rawURL, "•") {
		return nil
	}
	if !strings.HasPrefix(rawURL, "https://") {
		return fmt.Errorf("%s must start with https:// or be empty", fieldName)
	}
	host := strings.TrimPrefix(rawURL, "https://")
	if idx := strings.IndexAny(host, ":/"); idx >= 0 {
		host = host[:idx]
	}
	host = strings.ToLower(host)
	blockedPrefixes := []string{"localhost", "127.", "10.", "172.16.", "172.17.", "172.18.", "172.19.",
		"172.20.", "172.21.", "172.22.", "172.23.", "172.24.", "172.25.", "172.26.", "172.27.",
		"172.28.", "172.29.", "172.30.", "172.31.", "192.168.", "169.254.", "[::1]", "0.0.0.0"}
	for _, p := range blockedPrefixes {
		if strings.HasPrefix(host, p) {
			return fmt.Errorf("%s must not target private/internal addresses", fieldName)
		}
	}
	return nil
}

// validateGovernorLogging validates logging configuration values.
func validateGovernorLogging(dir string, maxSizeMB, maxAgeDays int) error {
	if dir != "" && !strings.HasPrefix(dir, requiredLoggingDirPrefix) {
		return fmt.Errorf("logging dir must start with %s", requiredLoggingDirPrefix)
	}
	if maxSizeMB != 0 && (maxSizeMB < minLoggingMaxSizeMB || maxSizeMB > maxLoggingMaxSizeMB) {
		return fmt.Errorf("maxSizeMB must be between %d and %d", minLoggingMaxSizeMB, maxLoggingMaxSizeMB)
	}
	if maxAgeDays != 0 && (maxAgeDays < minLoggingMaxAgeDays || maxAgeDays > maxLoggingMaxAgeDays) {
		return fmt.Errorf("maxAgeDays must be between %d and %d", minLoggingMaxAgeDays, maxLoggingMaxAgeDays)
	}
	return nil
}

// validateGovernorLabels validates that label strings do not contain HTML tags.
func validateGovernorLabels(labels []string) error {
	for _, label := range labels {
		if containsHTMLTags(label) {
			return fmt.Errorf("label %q must not contain HTML tags", label)
		}
	}
	return nil
}

func knownRolesList() string {
	roles := make([]string, 0, len(knownRoles))
	for r := range knownRoles {
		roles = append(roles, r)
	}
	return strings.Join(roles, ", ")
}

// agentRepoRefPattern matches a repos-scope entry: a bare repository name, or
// an explicit "owner/name" cross-org reference. Deliberately the same shape
// project.repos accepts, so an operator can copy an entry across verbatim.
var agentRepoRefPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?$`)

// validateAgentRepoRef rejects a scope entry that cannot name a repository —
// a URL, a path, an owner/name/extra triple. Catching it here means the
// operator sees it on the request that caused it rather than as an agent that
// silently has nowhere to work.
func validateAgentRepoRef(s string) error {
	if len(s) > 200 {
		return fmt.Errorf("repos entry %q is too long", s)
	}
	if !agentRepoRefPattern.MatchString(s) {
		return fmt.Errorf("repos entry %q must be a repository name (\"console\") or an owner/name reference (\"laredo/cuga-agent\")", s)
	}
	return nil
}
