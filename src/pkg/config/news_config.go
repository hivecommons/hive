package config

import (
	"fmt"
	"strings"
	"time"
)

const (
	// defaultNewsPublishAt is the default dashboard.news.publish_at.
	defaultNewsPublishAt = 6 * time.Hour
	// defaultNewsWindowH is the default dashboard.news.window_h.
	defaultNewsWindowH = 24
	// MaxNewsWindowH is the longest period one edition may cover: 7 days.
	MaxNewsWindowH = 7 * hoursPerDay
	// defaultNewsModelDailyTokens is the default model budget per day.
	defaultNewsModelDailyTokens = 20000
	// Defaults of the limits on real pictures.
	defaultNewsImagesPerEdition = 5
	defaultNewsImageMaxMB       = 2
	defaultNewsImagesTotalMB    = 256
	bytesPerMB                  = 1 << 20
	// Defaults for optional pictures made by an image model (#28916).
	defaultNewsImageModel              = "gpt-image-1"
	defaultNewsImageModelSpendLimitUSD = 0.50
	defaultNewsImageModelCostPerImage  = 0.04
	// newsClockLayout is the form of dashboard.news.publish_at.
	newsClockLayout = "15:04"
)

// DashboardNewsConfig is dashboard.news, the Hive News section: a daily
// summary of what was finished and what is being worked on in every project
// (hivecommons/hive#28901).
type DashboardNewsConfig struct {
	// Enabled turns the section and its daily edition on. Default true.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// PublishAt is the time of day an edition is made, as HH:MM on a 24 hour
	// clock in the hive's own time zone. Empty or not a time means 06:00.
	PublishAt string `yaml:"publish_at,omitempty" json:"publish_at,omitempty"`
	// WindowH is how many hours an edition looks back. 0 means the default
	// (24); at most 168.
	WindowH int `yaml:"window_h,omitempty" json:"window_h,omitempty"`
	// ModelDailyTokens is the token budget per day for the model that words
	// the stories. 0 means the default (20000); negative turns the model
	// off, and every story keeps its plain words.
	ModelDailyTokens int `yaml:"model_daily_tokens,omitempty" json:"model_daily_tokens,omitempty"`
	// ModelWritesPrivate lets the model word stories whose repositories are
	// all private. Default false: no title from a private repository is
	// sent to any model, so those stories keep their plain words.
	ModelWritesPrivate bool `yaml:"model_writes_private,omitempty" json:"model_writes_private,omitempty"`
	// ImagesPerEdition is how many real pictures from pull requests and
	// issues one edition keeps. 0 means the default (5); negative turns real
	// pictures off.
	ImagesPerEdition int `yaml:"images_per_edition,omitempty" json:"images_per_edition,omitempty"`
	// ImageMaxMB is the largest picture kept, in megabytes. 0 means 2.
	ImageMaxMB int `yaml:"image_max_mb,omitempty" json:"image_max_mb,omitempty"`
	// ImagesTotalMB is the space all kept pictures may use, in megabytes.
	// 0 means 256.
	ImagesTotalMB int `yaml:"images_total_mb,omitempty" json:"images_total_mb,omitempty"`
	// ImageModelEnabled turns on optional pictures made by an image model
	// for public stories without a real picture (#28916). Off by default
	// because it sends story text to a model.
	ImageModelEnabled bool `yaml:"image_model_enabled,omitempty" json:"image_model_enabled,omitempty"`
	// ImageModel names the image model to call when ImageModelEnabled is true.
	// Empty means the default ("gpt-image-1").
	ImageModel string `yaml:"image_model,omitempty" json:"image_model,omitempty"`
	// ImageModelGateway names the model gateway to route image requests to.
	// Empty uses the hive's default gateway or LiteLLM endpoint.
	ImageModelGateway string `yaml:"image_model_gateway,omitempty" json:"image_model_gateway,omitempty"`
	// ImageModelSpendLimitUSD is the per-edition spending limit in USD for
	// image model pictures. 0 means the default ($0.50).
	ImageModelSpendLimitUSD float64 `yaml:"image_model_spend_limit_usd,omitempty" json:"image_model_spend_limit_usd,omitempty"`
	// ShowHighlights, ShowThemes and ShowProjects choose the parts of the
	// page: the highlights, a section per kind of work and the list by
	// project. Each defaults to true. They change what is shown, never what
	// an edition holds.
	ShowHighlights *bool `yaml:"show_highlights,omitempty" json:"show_highlights,omitempty"`
	ShowThemes     *bool `yaml:"show_themes,omitempty" json:"show_themes,omitempty"`
	ShowProjects   *bool `yaml:"show_projects,omitempty" json:"show_projects,omitempty"`
}

// NewsSections says which parts of the page are shown.
type NewsSections struct {
	Highlights bool `json:"highlights"`
	Themes     bool `json:"themes"`
	Projects   bool `json:"projects"`
}

// NewsShownSections is the effective dashboard.news.show_*.
func (c *Config) NewsShownSections() NewsSections {
	on := func(v *bool) bool { return v == nil || *v }
	if c == nil {
		return NewsSections{Highlights: true, Themes: true, Projects: true}
	}
	n := c.Dashboard.News
	return NewsSections{Highlights: on(n.ShowHighlights), Themes: on(n.ShowThemes), Projects: on(n.ShowProjects)}
}

// ParseNewsPublishAt reads an HH:MM time of day as time since midnight.
func ParseNewsPublishAt(s string) (time.Duration, error) {
	t, err := time.Parse(newsClockLayout, strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("publish time %q is not HH:MM on a 24 hour clock", s)
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, nil
}

// NewsEnabled is the effective dashboard.news.enabled.
func (c *Config) NewsEnabled() bool {
	return c != nil && (c.Dashboard.News.Enabled == nil || *c.Dashboard.News.Enabled)
}

// NewsPublishAt is the effective dashboard.news.publish_at, since midnight.
func (c *Config) NewsPublishAt() time.Duration {
	if c != nil {
		if at, err := ParseNewsPublishAt(c.Dashboard.News.PublishAt); err == nil {
			return at
		}
	}
	return defaultNewsPublishAt
}

// NewsWindow is the effective dashboard.news.window_h.
func (c *Config) NewsWindow() time.Duration {
	h := defaultNewsWindowH
	if c != nil && c.Dashboard.News.WindowH > 0 {
		h = min(c.Dashboard.News.WindowH, MaxNewsWindowH)
	}
	return time.Duration(h) * time.Hour
}

// NewsModelDailyTokens is the effective dashboard.news.model_daily_tokens;
// 0 or less means the model is off.
func (c *Config) NewsModelDailyTokens() int {
	if c == nil || c.Dashboard.News.ModelDailyTokens == 0 {
		return defaultNewsModelDailyTokens
	}
	return max(c.Dashboard.News.ModelDailyTokens, 0)
}

// NewsModelWritesPrivate is the effective
// dashboard.news.model_writes_private: false (also for a nil config) keeps
// every story of private repositories in plain words.
func (c *Config) NewsModelWritesPrivate() bool {
	return c != nil && c.Dashboard.News.ModelWritesPrivate
}

// NewsImageLimits is the effective picture limits: per edition, bytes for
// one picture and bytes for all pictures. A per-edition count of 0 means off.
func (c *Config) NewsImageLimits() (perEdition int, maxBytes, totalBytes int64) {
	perEdition, maxMB, totalMB := defaultNewsImagesPerEdition, defaultNewsImageMaxMB, defaultNewsImagesTotalMB
	if c != nil {
		n := c.Dashboard.News
		if n.ImagesPerEdition != 0 {
			perEdition = max(n.ImagesPerEdition, 0)
		}
		if n.ImageMaxMB > 0 {
			maxMB = n.ImageMaxMB
		}
		if n.ImagesTotalMB > 0 {
			totalMB = n.ImagesTotalMB
		}
	}
	return perEdition, int64(maxMB) * bytesPerMB, int64(totalMB) * bytesPerMB
}

// NewsImageModelEnabled reports whether optional image-model pictures are on.
func (c *Config) NewsImageModelEnabled() bool {
	return c != nil && c.Dashboard.News.ImageModelEnabled
}

// NewsImageModel is the effective dashboard.news.image_model.
func (c *Config) NewsImageModel() string {
	if c != nil {
		if m := strings.TrimSpace(c.Dashboard.News.ImageModel); m != "" {
			return m
		}
	}
	return defaultNewsImageModel
}

// NewsImageModelSpendLimitUSD is the effective per-edition spending limit.
func (c *Config) NewsImageModelSpendLimitUSD() float64 {
	if c != nil && c.Dashboard.News.ImageModelSpendLimitUSD > 0 {
		return c.Dashboard.News.ImageModelSpendLimitUSD
	}
	return defaultNewsImageModelSpendLimitUSD
}

// NewsImageModelCostPerImageUSD is the estimated cost of one generated image.
func (c *Config) NewsImageModelCostPerImageUSD() float64 {
	return defaultNewsImageModelCostPerImage
}

// NewsImageModelEndpoint resolves the OpenAI-compatible endpoint, API key,
// and gateway name for Hive News image generation.
func (c *Config) NewsImageModelEndpoint() (endpoint, apiKey, gatewayName string) {
	if c == nil {
		return "", "", ""
	}
	name := strings.TrimSpace(c.Dashboard.News.ImageModelGateway)
	if gw := c.Governor.ResolveGateway(name); gw != nil {
		return strings.TrimSpace(gw.Endpoint), gw.ResolveAPIKey(), gw.Name
	}
	if name == "" && strings.TrimSpace(c.Governor.LiteLLM.Endpoint) != "" {
		return strings.TrimSpace(c.Governor.LiteLLM.Endpoint), c.Governor.LiteLLM.ResolveAPIKey(), "litellm"
	}
	return "", "", name
}
