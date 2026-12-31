package dashboard

import (
	"net/http"
)

// Experience layers (RFC #22969, ADR-0102 section 6): one bundle per hive ACMM
// level (L1-L6) and viewer tier (beginner, intermediate, advanced). A bundle
// decides which dashboard sections show and how they start out; it never
// changes permissions. The gate (GET /api/onboarding/status) decides whether
// the dashboard shows at all.
//
// This file is the source of truth for the matrix. The browser fetches it from
// GET /api/experience/layers and applies the bundle under the fixed personal
// tier, so an L1 hive cannot be shown an L6-only control even if the viewer
// asked for the advanced tier. Section ids match static-src/js/layout.js
// DASHBOARD_LAYOUT_TEMPLATE; controls match data-experience-control attributes.

// ExperienceTier is a viewer tier, ordered beginner < intermediate < advanced.
type ExperienceTier string

// Viewer tiers, ordered beginner < intermediate < advanced.
const (
	ExperienceBeginner     ExperienceTier = "beginner"
	ExperienceIntermediate ExperienceTier = "intermediate"
	ExperienceAdvanced     ExperienceTier = "advanced"
)

// ExperienceAPIVersion is the only experience payload version this hive emits.
const ExperienceAPIVersion = "experience.hivecommons.dev/v1"

// experienceLevels is the ACMM range a bundle exists for.
var experienceLevels = []int{1, 2, 3, 4, 5, 6}

// experienceTiers is the tier order used by the API and the tests.
var experienceTiers = []string{
	string(ExperienceBeginner),
	string(ExperienceIntermediate),
	string(ExperienceAdvanced),
}

// experienceSections is DASHBOARD_LAYOUT_TEMPLATE.main in static-src/js/layout.js.
// Keep the order: clients use it to reject unknown ids and to order visibility.
var experienceSections = []string{
	"overview-section",
	"governor",
	"runs-section",
	"pr-throughput-section",
	"hive-news-section",
	"repos-section",
	"activity-monitor-section",
	"knowledge-section",
	"search-section",
	"inbox-section",
	"calendar-section",
	"meetings-section",
	"customers-section",
	"review-queue-section",
	"contributors-section",
	"advisory-section",
	"token-panel",
	"cost-panel",
	"sessions-section",
	"acmm-eval-section",
	"debug-section",
	"audit-section",
	"approvals-section",
	"nous-section",
	"logs-section",
	"agents-section",
	"agent-activity-section",
	"faq-section",
}

// ExperienceControl describes one control a layer may hide. MinLevel is the
// lowest ACMM level at which the control shows; Tier is the minimum viewer
// tier, empty meaning the control is not tier-gated (for example auto-merge,
// which RFC #22969 keeps visible to beginners once the hive reaches L6).
type ExperienceControl struct {
	ID       string `json:"id"`
	MinLevel int    `json:"minLevel"`
	Tier     string `json:"tier"`
}

// experienceControls mirrors the data-experience-control attributes the
// dashboard renders. A control absent from a bundle's AllowedControls list is
// hidden by the browser, independent of its own data-acmm-min fallback.
var experienceControls = []ExperienceControl{
	{ID: "repo-auto-merge", MinLevel: 6},
	{ID: "governor-bulk", MinLevel: 5, Tier: string(ExperienceAdvanced)},
	{ID: "debug-raw-ids", MinLevel: 3, Tier: string(ExperienceAdvanced)},
	{ID: "acmm-eval-controls", MinLevel: 2, Tier: string(ExperienceAdvanced)},
	{ID: "fleet-drift", MinLevel: 6, Tier: string(ExperienceIntermediate)},
}

// ExperienceDefaults are the starting presentation values a layer applies once,
// before the viewer's own tweaks. They are not permissions.
type ExperienceDefaults struct {
	// Density is the preferred spacing feel: compact, cozy or roomy.
	Density string `json:"density"`
	// AgentCards is cards or compact.
	AgentCards string `json:"agentCards"`
	// TrackerDensity is comfy or compact.
	TrackerDensity string `json:"trackerDensity"`
}

// ExperienceLayer is one resolved bundle.
type ExperienceLayer struct {
	Level             int                `json:"level"`
	Tier              string             `json:"tier"`
	VisibleSections   []string           `json:"visibleSections"`
	HiddenSections    []string           `json:"hiddenSections"`
	CollapsedSections []string           `json:"collapsedSections"`
	Defaults          ExperienceDefaults `json:"defaults"`
	AllowedControls   []string           `json:"allowedControls"`
	// FullConsole is true only for L6 + advanced: every dashboard section and
	// every control. It is the explicit opt-in RFC #22969 describes.
	FullConsole bool `json:"fullConsole"`
}

// ExperienceLayersResponse is GET /api/experience/layers.
type ExperienceLayersResponse struct {
	APIVersion string              `json:"apiVersion"`
	Levels     []int               `json:"levels"`
	Tiers      []string            `json:"tiers"`
	Sections   []string            `json:"sections"`
	Controls   []ExperienceControl `json:"controls"`
	Layers     []ExperienceLayer   `json:"layers"`
}

// experienceLevelSections lists the visible sections at each level and tier.
// Each level's beginner set contains the previous level's beginner set; the
// intermediate and advanced sets add to that level's beginner set. This keeps
// "an L1 hive never sees an L6-only control" true at every tier while still
// letting an L6 hive opt into the full console.
var experienceLevelSections = map[int]map[string][]string{
	1: {
		"beginner": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
		},
		"intermediate": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
			"knowledge-section", "inbox-section", "calendar-section",
		},
		"advanced": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"debug-section", "logs-section",
		},
	},
	2: {
		"beginner": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
		},
		"intermediate": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
		},
		"advanced": {
			"overview-section", "hive-news-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"acmm-eval-section", "audit-section", "debug-section", "logs-section",
		},
	},
	3: {
		"beginner": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section",
		},
		"intermediate": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section",
		},
		"advanced": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section",
			"token-panel", "acmm-eval-section", "audit-section", "debug-section", "logs-section",
		},
	},
	4: {
		"beginner": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
		},
		"intermediate": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section",
		},
		"advanced": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section",
			"governor", "token-panel", "acmm-eval-section", "audit-section", "debug-section", "logs-section",
		},
	},
	5: {
		"beginner": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"governor", "cost-panel",
		},
		"intermediate": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"governor", "cost-panel",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section", "customers-section",
		},
		"advanced": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"governor", "cost-panel",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"repos-section", "runs-section", "customers-section",
			"token-panel", "acmm-eval-section", "audit-section", "debug-section", "logs-section",
		},
	},
	6: {
		"beginner": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"governor", "cost-panel",
			"repos-section", "agent-activity-section",
		},
		"intermediate": {
			"overview-section", "sessions-section", "agents-section", "faq-section",
			"advisory-section", "activity-monitor-section",
			"pr-throughput-section", "hive-news-section", "review-queue-section", "approvals-section",
			"governor", "cost-panel",
			"repos-section", "agent-activity-section",
			"knowledge-section", "inbox-section", "calendar-section",
			"search-section", "contributors-section", "meetings-section",
			"runs-section", "customers-section",
		},
		"advanced": {
			// Every section in experienceSections, today's full dashboard.
			"overview-section", "governor", "runs-section", "pr-throughput-section",
			"hive-news-section", "repos-section", "activity-monitor-section",
			"knowledge-section", "search-section", "inbox-section", "calendar-section",
			"meetings-section", "customers-section", "review-queue-section",
			"contributors-section", "advisory-section", "token-panel", "cost-panel",
			"sessions-section", "acmm-eval-section", "debug-section", "audit-section",
			"approvals-section", "nous-section", "logs-section", "agents-section",
			"agent-activity-section", "faq-section",
		},
	},
}

// experienceCollapsedDefaults is the set a layer collapses the first time it is
// applied. FAQ stays tucked for beginners; debug and logs stay tucked until the
// viewer reaches the advanced tier at that level.
var experienceCollapsedDefaults = map[string][]string{
	"beginner":     {"faq-section"},
	"intermediate": {"faq-section", "debug-section", "logs-section"},
	"advanced":     {},
}

// experienceDefaults returns the presentation defaults for a tier.
func experienceDefaults(tier ExperienceTier) ExperienceDefaults {
	switch tier {
	case ExperienceAdvanced:
		return ExperienceDefaults{Density: "compact", AgentCards: "cards", TrackerDensity: "comfy"}
	case ExperienceIntermediate:
		return ExperienceDefaults{Density: "cozy", AgentCards: "cards", TrackerDensity: "comfy"}
	default:
		return ExperienceDefaults{Density: "cozy", AgentCards: "compact", TrackerDensity: "compact"}
	}
}

// experienceTierRank orders tiers; unknown tiers rank as beginner so a bad
// persisted value can never unlock an advanced bundle.
func experienceTierRank(tier string) int {
	switch ExperienceTier(tier) {
	case ExperienceAdvanced:
		return 2
	case ExperienceIntermediate:
		return 1
	default:
		return 0
	}
}

// NormalizeExperienceTier returns a known tier, defaulting to beginner.
func NormalizeExperienceTier(tier string) ExperienceTier {
	switch ExperienceTier(tier) {
	case ExperienceBeginner, ExperienceIntermediate, ExperienceAdvanced:
		return ExperienceTier(tier)
	default:
		return ExperienceBeginner
	}
}

// ClampACMMLevel maps an unset or out-of-range level onto L1-L6. An unconfigured
// hive (0) starts at L1, the same default the dashboard shows.
func ClampACMMLevel(level int) int {
	if level < 1 {
		return 1
	}
	if level > 6 {
		return 6
	}
	return level
}

// ResolveExperience returns the bundle for one level and tier. The bool is
// false only when the matrix is malformed (not reachable through the public
// API), so callers can fail closed to L1 beginner.
func ResolveExperience(level int, tier string) (ExperienceLayer, bool) {
	level = ClampACMMLevel(level)
	tier = string(NormalizeExperienceTier(tier))
	byTier, ok := experienceLevelSections[level]
	if !ok {
		return ExperienceLayer{}, false
	}
	visible, ok := byTier[tier]
	if !ok {
		return ExperienceLayer{}, false
	}
	seen := make(map[string]bool, len(visible))
	visibleOut := make([]string, 0, len(visible))
	for _, id := range experienceSections {
		if !experienceSectionIn(visible, id) || seen[id] {
			continue
		}
		seen[id] = true
		visibleOut = append(visibleOut, id)
	}
	hidden := make([]string, 0, len(experienceSections)-len(visibleOut))
	for _, id := range experienceSections {
		if !seen[id] {
			hidden = append(hidden, id)
		}
	}
	allowed := make([]string, 0, len(experienceControls))
	for _, c := range experienceControls {
		if level < c.MinLevel {
			continue
		}
		if c.Tier != "" && experienceTierRank(tier) < experienceTierRank(c.Tier) {
			continue
		}
		allowed = append(allowed, c.ID)
	}
	return ExperienceLayer{
		Level:             level,
		Tier:              tier,
		VisibleSections:   visibleOut,
		HiddenSections:    hidden,
		CollapsedSections: append([]string(nil), experienceCollapsedDefaults[tier]...),
		Defaults:          experienceDefaults(NormalizeExperienceTier(tier)),
		AllowedControls:   allowed,
		FullConsole:       level == 6 && tier == string(ExperienceAdvanced),
	}, true
}

// experienceSectionIn reports whether id is in list. The lists are tiny (at
// most 28 entries) and built once per request, so a linear scan is cheaper and
// clearer than a set allocation here.
func experienceSectionIn(list []string, id string) bool {
	for _, candidate := range list {
		if candidate == id {
			return true
		}
	}
	return false
}

// ExperienceLayers returns the payload GET /api/experience/layers serves: the
// catalog plus all 18 resolved bundles, in level then tier order.
func ExperienceLayers() ExperienceLayersResponse {
	layers := make([]ExperienceLayer, 0, len(experienceLevels)*len(experienceTiers))
	for _, level := range experienceLevels {
		for _, tier := range experienceTiers {
			layer, ok := ResolveExperience(level, tier)
			if !ok {
				continue
			}
			layers = append(layers, layer)
		}
	}
	return ExperienceLayersResponse{
		APIVersion: ExperienceAPIVersion,
		Levels:     append([]int(nil), experienceLevels...),
		Tiers:      append([]string(nil), experienceTiers...),
		Sections:   append([]string(nil), experienceSections...),
		Controls:   append([]ExperienceControl(nil), experienceControls...),
		Layers:     layers,
	}
}

// handleExperienceLayers serves GET /api/experience/layers. Presentation
// metadata only: public, cacheable for five minutes. The gate and the ACMM
// level are what decide whether a bundle applies; this response grants nothing.
func (s *Server) handleExperienceLayers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	jsonResponse(w, ExperienceLayers())
}
