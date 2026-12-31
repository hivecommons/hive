package config

import (
	"testing"
	"time"
)

// The dashboard.news accessors (hivecommons/hive#28901, #28916) apply the
// documented defaults on a nil or zero-valued config, so a hive that never
// writes a news block still gets a working Hive News section. These cases pin
// every default and every explicit override, including the clamps.

func TestNewsEnabled(t *testing.T) {
	var nilConfig *Config
	if nilConfig.NewsEnabled() {
		t.Fatal("nil config must report news disabled")
	}
	c := &Config{}
	if !c.NewsEnabled() {
		t.Fatal("unset enabled must default to true")
	}
	c.Dashboard.News.Enabled = boolPtr(false)
	if c.NewsEnabled() {
		t.Fatal("explicit false must disable news")
	}
}

func TestNewsShownSections(t *testing.T) {
	var nilConfig *Config
	if got := nilConfig.NewsShownSections(); !got.Highlights || !got.Themes || !got.Projects {
		t.Fatalf("nil config must show every section, got %+v", got)
	}
	if got := (&Config{}).NewsShownSections(); !got.Highlights || !got.Themes || !got.Projects {
		t.Fatalf("unset show_* must default to true, got %+v", got)
	}
	c := &Config{}
	c.Dashboard.News.ShowHighlights = boolPtr(false)
	c.Dashboard.News.ShowProjects = boolPtr(false)
	if got := c.NewsShownSections(); got.Highlights || !got.Themes || got.Projects {
		t.Fatalf("explicit show_* must be honoured, got %+v", got)
	}
}

func TestParseNewsPublishAt(t *testing.T) {
	if at, err := ParseNewsPublishAt("06:00"); err != nil || at != 6*time.Hour {
		t.Fatalf("ParseNewsPublishAt(\"06:00\") = %v, %v; want 6h, nil", at, err)
	}
	if at, err := ParseNewsPublishAt("  23:45\t"); err != nil || at != 23*time.Hour+45*time.Minute {
		t.Fatalf("ParseNewsPublishAt with whitespace = %v, %v; want 23h45m, nil", at, err)
	}
	for _, bad := range []string{"", "6am", "24:00", "12:60", "not-a-time"} {
		if _, err := ParseNewsPublishAt(bad); err == nil {
			t.Fatalf("ParseNewsPublishAt(%q) must fail", bad)
		}
	}
}

func TestNewsPublishAtEffective(t *testing.T) {
	var nilConfig *Config
	if got := nilConfig.NewsPublishAt(); got != defaultNewsPublishAt {
		t.Fatalf("nil config publish-at = %v, want default %v", got, defaultNewsPublishAt)
	}
	c := &Config{}
	c.Dashboard.News.PublishAt = "07:30"
	if got := c.NewsPublishAt(); got != 7*time.Hour+30*time.Minute {
		t.Fatalf("publish-at = %v, want 7h30m", got)
	}
	c.Dashboard.News.PublishAt = "garbage"
	if got := c.NewsPublishAt(); got != defaultNewsPublishAt {
		t.Fatalf("unparsable publish-at must fall back to default, got %v", got)
	}
}

func TestNewsWindow(t *testing.T) {
	var nilConfig *Config
	if got := nilConfig.NewsWindow(); got != 24*time.Hour {
		t.Fatalf("nil config window = %v, want 24h", got)
	}
	c := &Config{}
	c.Dashboard.News.WindowH = 8
	if got := c.NewsWindow(); got != 8*time.Hour {
		t.Fatalf("window = %v, want 8h", got)
	}
	c.Dashboard.News.WindowH = 5000
	if got := c.NewsWindow(); got != MaxNewsWindowH*time.Hour {
		t.Fatalf("window = %v, want clamped to %vh", got, MaxNewsWindowH)
	}
}

func TestNewsImageLimits(t *testing.T) {
	var nilConfig *Config
	per, maxB, totalB := nilConfig.NewsImageLimits()
	if per != defaultNewsImagesPerEdition || maxB != defaultNewsImageMaxMB*bytesPerMB || totalB != defaultNewsImagesTotalMB*bytesPerMB {
		t.Fatalf("nil config limits = %d, %d, %d; want defaults %d, %d, %d",
			per, maxB, totalB, defaultNewsImagesPerEdition, defaultNewsImageMaxMB*bytesPerMB, defaultNewsImagesTotalMB*bytesPerMB)
	}
	c := &Config{}
	c.Dashboard.News.ImagesPerEdition = -1 // negative turns real pictures off
	c.Dashboard.News.ImageMaxMB = 0        // 0 keeps the default
	c.Dashboard.News.ImagesTotalMB = 512
	per, maxB, totalB = c.NewsImageLimits()
	if per != 0 || maxB != defaultNewsImageMaxMB*bytesPerMB || totalB != 512*bytesPerMB {
		t.Fatalf("limits = %d, %d, %d; want 0, default MB, 512MB", per, maxB, totalB)
	}
}

func TestNewsImageModelSettings(t *testing.T) {
	var nilConfig *Config
	if nilConfig.NewsImageModelEnabled() {
		t.Fatal("nil config must leave image-model pictures off")
	}
	if got := nilConfig.NewsImageModel(); got != defaultNewsImageModel {
		t.Fatalf("nil config model = %q, want %q", got, defaultNewsImageModel)
	}
	if got := nilConfig.NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Fatalf("nil config spend limit = %v, want %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	if got := nilConfig.NewsImageModelCostPerImageUSD(); got != defaultNewsImageModelCostPerImage {
		t.Fatalf("nil config cost per image = %v, want %v", got, defaultNewsImageModelCostPerImage)
	}
	c := &Config{}
	c.Dashboard.News.ImageModelEnabled = true
	c.Dashboard.News.ImageModel = "  dall-e-3  "
	c.Dashboard.News.ImageModelSpendLimitUSD = 1.25
	if !c.NewsImageModelEnabled() {
		t.Fatal("explicit enable must hold")
	}
	if got := c.NewsImageModel(); got != "dall-e-3" {
		t.Fatalf("model = %q, want trimmed \"dall-e-3\"", got)
	}
	if got := c.NewsImageModelSpendLimitUSD(); got != 1.25 {
		t.Fatalf("spend limit = %v, want 1.25", got)
	}
	c.Dashboard.News.ImageModelSpendLimitUSD = -3
	if got := c.NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Fatalf("negative spend limit must fall back to default, got %v", got)
	}
	c.Dashboard.News.ImageModel = "   "
	if got := c.NewsImageModel(); got != defaultNewsImageModel {
		t.Fatalf("whitespace-only model must fall back to default, got %q", got)
	}
}

func TestNewsImageModelEndpoint(t *testing.T) {
	var nilConfig *Config
	if endpoint, key, gw := nilConfig.NewsImageModelEndpoint(); endpoint != "" || key != "" || gw != "" {
		t.Fatalf("nil config endpoint = %q, %q, %q; want all empty", endpoint, key, gw)
	}

	// A named image-model gateway resolves through the explicit gateways list.
	c := &Config{}
	c.Dashboard.News.ImageModelGateway = "corp"
	c.Governor = GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
		Gateways: []GatewayConfig{{Name: "corp", Endpoint: " https://gw.example.com "}},
	}}
	if endpoint, _, gw := c.NewsImageModelEndpoint(); endpoint != "https://gw.example.com" || gw != "corp" {
		t.Fatalf("named gateway endpoint = %q, %q; want https://gw.example.com, corp", endpoint, gw)
	}

	// An empty gateway name with only the legacy litellm block resolves to it.
	c = &Config{}
	c.Governor = GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
		LiteLLM: LiteLLMConfig{Endpoint: "https://litellm.example.com"},
	}}
	if endpoint, _, gw := c.NewsImageModelEndpoint(); endpoint != "https://litellm.example.com" || gw != LegacyLiteLLMGatewayName {
		t.Fatalf("legacy litellm endpoint = %q, %q; want https://litellm.example.com, litellm", endpoint, gw)
	}

	// A name that resolves to nothing reports the name back and no endpoint.
	c = &Config{}
	c.Dashboard.News.ImageModelGateway = "nope"
	if endpoint, _, gw := c.NewsImageModelEndpoint(); endpoint != "" || gw != "nope" {
		t.Fatalf("unknown gateway endpoint = %q, %q; want empty, nope", endpoint, gw)
	}
}
