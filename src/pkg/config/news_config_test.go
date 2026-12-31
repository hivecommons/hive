package config

import (
	"testing"
	"time"
)

// The image-model accessors added with #28916 default off, fall back to the
// documented defaults, and pass through explicit values. A nil *Config reads
// as off with defaults, never a panic.
func TestNewsImageModelSettings(t *testing.T) {
	var nilCfg *Config
	if nilCfg.NewsImageModelEnabled() {
		t.Error("nil config: NewsImageModelEnabled() = true, want false")
	}
	if got := nilCfg.NewsImageModel(); got != defaultNewsImageModel {
		t.Errorf("nil config: NewsImageModel() = %q, want %q", got, defaultNewsImageModel)
	}
	if got := nilCfg.NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Errorf("nil config: NewsImageModelSpendLimitUSD() = %v, want %v", got, defaultNewsImageModelSpendLimitUSD)
	}

	cfg := &Config{}
	if cfg.NewsImageModelEnabled() {
		t.Error("empty config: NewsImageModelEnabled() = true, want false")
	}
	if got := cfg.NewsImageModel(); got != "gpt-image-1" {
		t.Errorf("empty config: NewsImageModel() = %q, want gpt-image-1", got)
	}
	if got := cfg.NewsImageModelSpendLimitUSD(); got != 0.50 {
		t.Errorf("empty config: NewsImageModelSpendLimitUSD() = %v, want 0.50", got)
	}

	cfg.Dashboard.News.ImageModelEnabled = true
	cfg.Dashboard.News.ImageModel = "  dall-e-3  "
	cfg.Dashboard.News.ImageModelSpendLimitUSD = 0.25
	if !cfg.NewsImageModelEnabled() {
		t.Error("NewsImageModelEnabled() = false after setting it")
	}
	if got := cfg.NewsImageModel(); got != "dall-e-3" {
		t.Errorf("NewsImageModel() = %q, want dall-e-3 (trimmed)", got)
	}
	if got := cfg.NewsImageModelSpendLimitUSD(); got != 0.25 {
		t.Errorf("NewsImageModelSpendLimitUSD() = %v, want 0.25", got)
	}

	cfg.Dashboard.News.ImageModel = "   "
	if got := cfg.NewsImageModel(); got != "gpt-image-1" {
		t.Errorf("whitespace model: NewsImageModel() = %q, want the default", got)
	}
	cfg.Dashboard.News.ImageModelSpendLimitUSD = -1
	if got := cfg.NewsImageModelSpendLimitUSD(); got != 0.50 {
		t.Errorf("negative limit: NewsImageModelSpendLimitUSD() = %v, want the default", got)
	}
	if got := cfg.NewsImageModelCostPerImageUSD(); got != 0.04 {
		t.Errorf("NewsImageModelCostPerImageUSD() = %v, want 0.04", got)
	}
}

// NewsImageModelEndpoint routes through the named gateway when one is
// configured, falls back to the LiteLLM endpoint only for the empty (default)
// name, and reports the unresolved name verbatim when nothing matches.
func TestNewsImageModelEndpoint(t *testing.T) {
	var nilCfg *Config
	if ep, key, gw := nilCfg.NewsImageModelEndpoint(); ep != "" || key != "" || gw != "" {
		t.Errorf("nil config: NewsImageModelEndpoint() = %q, %q, %q, want empties", ep, key, gw)
	}

	t.Setenv("HIVE_TEST_NEWS_GW_KEY", "sk-news-test")
	cfg := &Config{
		Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageModelGateway: "corp"}},
		Governor: GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
			Gateways: []GatewayConfig{
				{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1"},
				{Name: "corp", Endpoint: " https://litellm.internal:4000 ", APIKeyEnv: "HIVE_TEST_NEWS_GW_KEY"},
			},
		}},
	}
	ep, key, gw := cfg.NewsImageModelEndpoint()
	if ep != "https://litellm.internal:4000" || key != "sk-news-test" || gw != "corp" {
		t.Errorf("named gateway: NewsImageModelEndpoint() = %q, %q, %q", ep, key, gw)
	}

	// Empty name with no gateways resolves to the LiteLLM endpoint. The key
	// is not asserted: it may come from a file mount only the live hive has.
	litellm := &Config{
		Governor: GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
			LiteLLM: LiteLLMConfig{Endpoint: " https://litellm.example.com "},
		}},
	}
	ep, _, gw = litellm.NewsImageModelEndpoint()
	if ep != "https://litellm.example.com" || gw != "litellm" {
		t.Errorf("litellm fallback: NewsImageModelEndpoint() = %q, %q, want the litellm endpoint", ep, gw)
	}

	// A named gateway that does not resolve never falls back to LiteLLM: the
	// operator asked for a specific route and gets an error-sized answer.
	cfg.Dashboard.News.ImageModelGateway = "nope"
	if ep, key, gw := cfg.NewsImageModelEndpoint(); ep != "" || key != "" || gw != "nope" {
		t.Errorf("unknown gateway: NewsImageModelEndpoint() = %q, %q, %q, want empty route named nope", ep, key, gw)
	}

	// Nothing configured at all: no endpoint, no default gateway name.
	bare := &Config{}
	if ep, key, gw := bare.NewsImageModelEndpoint(); ep != "" || key != "" || gw != "" {
		t.Errorf("bare config: NewsImageModelEndpoint() = %q, %q, %q, want empties", ep, key, gw)
	}
}

// The rest of dashboard.news keeps its documented defaults: enabled, 06:00
// publish time, a 24h window clamped to 7 days, picture limits, and all page
// sections shown.
func TestNewsDefaults(t *testing.T) {
	var nilCfg *Config
	if nilCfg.NewsEnabled() {
		t.Error("nil config: NewsEnabled() = true, want false")
	}
	if got := nilCfg.NewsPublishAt(); got != 6*time.Hour {
		t.Errorf("nil config: NewsPublishAt() = %v, want 6h", got)
	}
	if got := nilCfg.NewsWindow(); got != 24*time.Hour {
		t.Errorf("nil config: NewsWindow() = %v, want 24h", got)
	}
	per, maxB, totalB := nilCfg.NewsImageLimits()
	if per != 5 || maxB != 2*bytesPerMB || totalB != 256*bytesPerMB {
		t.Errorf("nil config: NewsImageLimits() = %d, %d, %d, want 5, 2MB, 256MB", per, maxB, totalB)
	}
	if s := nilCfg.NewsShownSections(); !s.Highlights || !s.Themes || !s.Projects {
		t.Errorf("nil config: NewsShownSections() = %+v, want all true", s)
	}

	off := false
	cfg := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{
		Enabled:          &off,
		PublishAt:        "07:30",
		WindowH:          999,
		ShowThemes:       &off,
		ImagesPerEdition: -1,
		ImageMaxMB:       4,
		ImagesTotalMB:    512,
	}}}
	if cfg.NewsEnabled() {
		t.Error("explicit enabled=false not honored")
	}
	if got := cfg.NewsPublishAt(); got != 7*time.Hour+30*time.Minute {
		t.Errorf("NewsPublishAt() = %v, want 7h30m", got)
	}
	if got := cfg.NewsWindow(); got != MaxNewsWindowH*time.Hour {
		t.Errorf("NewsWindow() = %v, want clamped to %vh", got, MaxNewsWindowH)
	}
	per, maxB, totalB = cfg.NewsImageLimits()
	if per != 0 || maxB != 4*bytesPerMB || totalB != 512*bytesPerMB {
		t.Errorf("NewsImageLimits() = %d, %d, %d, want 0, 4MB, 512MB", per, maxB, totalB)
	}
	if s := cfg.NewsShownSections(); !s.Highlights || s.Themes || !s.Projects {
		t.Errorf("NewsShownSections() = %+v, want only themes off", s)
	}

	cfg.Dashboard.News.PublishAt = "not a time"
	if got := cfg.NewsPublishAt(); got != defaultNewsPublishAt {
		t.Errorf("invalid publish time: NewsPublishAt() = %v, want the default", got)
	}
	if _, err := ParseNewsPublishAt(" 23:45 "); err != nil {
		t.Errorf("ParseNewsPublishAt(\" 23:45 \") error = %v, want none (trimmed)", err)
	}
	if _, err := ParseNewsPublishAt("25:99"); err == nil {
		t.Error("ParseNewsPublishAt(\"25:99\") = no error, want one")
	}
}
