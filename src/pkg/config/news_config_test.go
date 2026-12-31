package config

import (
	"strings"
	"testing"
	"time"
)

// newsTestConfig builds a Config whose dashboard.news is n, so every test
// below exercises the getters on the real nesting they read.
func newsTestConfig(n DashboardNewsConfig) *Config {
	return &Config{Dashboard: DashboardConfig{News: n}}
}

// TestNewsShownSectionsDefaults pins that a hive that says nothing shows all
// three parts of the page, including on a nil Config (the dashboard's zero
// value before the config loads).
func TestNewsShownSectionsDefaults(t *testing.T) {
	want := NewsSections{Highlights: true, Themes: true, Projects: true}
	var nilCfg *Config
	if got := nilCfg.NewsShownSections(); got != want {
		t.Errorf("nil Config NewsShownSections() = %+v, want %+v", got, want)
	}
	if got := newsTestConfig(DashboardNewsConfig{}).NewsShownSections(); got != want {
		t.Errorf("empty news NewsShownSections() = %+v, want %+v", got, want)
	}
}

// TestNewsShownSectionsExplicitOff confirms each show_* flag hides exactly
// its own part and nothing else.
func TestNewsShownSectionsExplicitOff(t *testing.T) {
	off := false
	got := newsTestConfig(DashboardNewsConfig{ShowHighlights: &off}).NewsShownSections()
	if got.Highlights {
		t.Error("ShowHighlights: false still shows highlights")
	}
	if !got.Themes || !got.Projects {
		t.Errorf("ShowHighlights: false must not hide other parts, got %+v", got)
	}

	got = newsTestConfig(DashboardNewsConfig{ShowThemes: &off}).NewsShownSections()
	if got.Themes {
		t.Error("ShowThemes: false still shows themes")
	}
	if !got.Highlights || !got.Projects {
		t.Errorf("ShowThemes: false must not hide other parts, got %+v", got)
	}

	got = newsTestConfig(DashboardNewsConfig{ShowProjects: &off}).NewsShownSections()
	if got.Projects {
		t.Error("ShowProjects: false still shows projects")
	}
	if !got.Highlights || !got.Themes {
		t.Errorf("ShowProjects: false must not hide other parts, got %+v", got)
	}
}

// TestNewsEnabled pins the effective switch: nil Config is off (there is no
// hive), an unset pointer is on, and only an explicit false turns it off.
func TestNewsEnabled(t *testing.T) {
	var nilCfg *Config
	if nilCfg.NewsEnabled() {
		t.Error("nil Config NewsEnabled() = true, want false")
	}
	if !newsTestConfig(DashboardNewsConfig{}).NewsEnabled() {
		t.Error("unset enabled must default to true")
	}
	on, off := true, false
	if !newsTestConfig(DashboardNewsConfig{Enabled: &on}).NewsEnabled() {
		t.Error("explicit enabled: true returned false")
	}
	if newsTestConfig(DashboardNewsConfig{Enabled: &off}).NewsEnabled() {
		t.Error("explicit enabled: false returned true")
	}
}

// TestParseNewsPublishAt covers the HH:MM reader: the plain form, surrounding
// whitespace, midnight, a one-digit hour (time.Parse's "15" reads one or two
// digits, so "6:00" is the same 6am as "06:00"), and the rejections (wrong
// shape, out-of-range hour, empty) with an error that quotes the bad input.
func TestParseNewsPublishAt(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want time.Duration
	}{
		{"06:00", 6 * time.Hour},
		{" 23:45 ", 23*time.Hour + 45*time.Minute},
		{"00:00", 0},
		{"6:00", 6 * time.Hour},
	} {
		got, err := ParseNewsPublishAt(tt.in)
		if err != nil {
			t.Errorf("ParseNewsPublishAt(%q) error = %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseNewsPublishAt(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
	for _, bad := range []string{"", "25:00", "12:5", "twelve", "12:00:00"} {
		got, err := ParseNewsPublishAt(bad)
		if err == nil {
			t.Errorf("ParseNewsPublishAt(%q) = %v, want an error", bad, got)
			continue
		}
		if !strings.Contains(err.Error(), bad) {
			t.Errorf("ParseNewsPublishAt(%q) error %q does not quote the input", bad, err)
		}
		if got != 0 {
			t.Errorf("ParseNewsPublishAt(%q) duration = %v, want 0 on error", bad, got)
		}
	}
}

// TestNewsPublishAt pins the effective publish time: unset or unreadable
// falls back to 06:00, a valid HH:MM is honored.
func TestNewsPublishAt(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.NewsPublishAt(); got != defaultNewsPublishAt {
		t.Errorf("nil Config NewsPublishAt() = %v, want %v", got, defaultNewsPublishAt)
	}
	if got := newsTestConfig(DashboardNewsConfig{}).NewsPublishAt(); got != defaultNewsPublishAt {
		t.Errorf("unset publish_at = %v, want %v", got, defaultNewsPublishAt)
	}
	if got := newsTestConfig(DashboardNewsConfig{PublishAt: "not a time"}).NewsPublishAt(); got != defaultNewsPublishAt {
		t.Errorf("unreadable publish_at = %v, want the default %v", got, defaultNewsPublishAt)
	}
	if got := newsTestConfig(DashboardNewsConfig{PublishAt: "08:30"}).NewsPublishAt(); got != 8*time.Hour+30*time.Minute {
		t.Errorf("publish_at 08:30 = %v, want 8h30m", got)
	}
}

// TestNewsWindow pins the look-back window: the default, an explicit value,
// and the 7-day cap.
func TestNewsWindow(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.NewsWindow(); got != 24*time.Hour {
		t.Errorf("nil Config NewsWindow() = %v, want 24h", got)
	}
	if got := newsTestConfig(DashboardNewsConfig{}).NewsWindow(); got != 24*time.Hour {
		t.Errorf("window_h 0 = %v, want the 24h default", got)
	}
	if got := newsTestConfig(DashboardNewsConfig{WindowH: 48}).NewsWindow(); got != 48*time.Hour {
		t.Errorf("window_h 48 = %v, want 48h", got)
	}
	if got := newsTestConfig(DashboardNewsConfig{WindowH: 100000}).NewsWindow(); got != MaxNewsWindowH*time.Hour {
		t.Errorf("window_h 100000 = %v, want the cap %vh", got, MaxNewsWindowH)
	}
}

// TestNewsImageLimits pins the effective picture limits: the defaults, each
// override, and that a negative per-edition count means off (0) without
// touching the byte limits.
func TestNewsImageLimits(t *testing.T) {
	var nilCfg *Config
	perEdition, maxBytes, totalBytes := nilCfg.NewsImageLimits()
	if perEdition != defaultNewsImagesPerEdition || maxBytes != defaultNewsImageMaxMB*bytesPerMB || totalBytes != defaultNewsImagesTotalMB*bytesPerMB {
		t.Errorf("nil Config NewsImageLimits() = %d, %d, %d, want the defaults %d, %d, %d",
			perEdition, maxBytes, totalBytes, defaultNewsImagesPerEdition, defaultNewsImageMaxMB*bytesPerMB, defaultNewsImagesTotalMB*bytesPerMB)
	}

	perEdition, maxBytes, totalBytes = newsTestConfig(DashboardNewsConfig{
		ImagesPerEdition: 2,
		ImageMaxMB:       1,
		ImagesTotalMB:    64,
	}).NewsImageLimits()
	if perEdition != 2 || maxBytes != bytesPerMB || totalBytes != 64*bytesPerMB {
		t.Errorf("explicit limits = %d, %d, %d, want 2, %d, %d", perEdition, maxBytes, totalBytes, bytesPerMB, 64*bytesPerMB)
	}

	// A negative count turns real pictures off; the byte caps stay at their
	// defaults rather than being read as overrides.
	perEdition, maxBytes, totalBytes = newsTestConfig(DashboardNewsConfig{ImagesPerEdition: -3}).NewsImageLimits()
	if perEdition != 0 {
		t.Errorf("images_per_edition -3 = %d, want 0 (off)", perEdition)
	}
	if maxBytes != defaultNewsImageMaxMB*bytesPerMB || totalBytes != defaultNewsImagesTotalMB*bytesPerMB {
		t.Errorf("images_per_edition -3 changed the byte caps: %d, %d", maxBytes, totalBytes)
	}

	// Non-positive megabyte values keep the defaults (0 means "default", and
	// a negative must not shrink the cap to zero or below).
	_, maxBytes, totalBytes = newsTestConfig(DashboardNewsConfig{ImageMaxMB: -5, ImagesTotalMB: -5}).NewsImageLimits()
	if maxBytes != defaultNewsImageMaxMB*bytesPerMB || totalBytes != defaultNewsImagesTotalMB*bytesPerMB {
		t.Errorf("negative megabyte values = %d, %d, want the defaults %d, %d",
			maxBytes, totalBytes, defaultNewsImageMaxMB*bytesPerMB, defaultNewsImagesTotalMB*bytesPerMB)
	}
}

// TestNewsImageModelSettings pins the image-model accessors: the switch, the
// model name, the spend limit and the per-image cost estimate.
func TestNewsImageModelSettings(t *testing.T) {
	var nilCfg *Config
	if nilCfg.NewsImageModelEnabled() {
		t.Error("nil Config NewsImageModelEnabled() = true, want false")
	}
	if newsTestConfig(DashboardNewsConfig{}).NewsImageModelEnabled() {
		t.Error("image_model_enabled must default to false")
	}
	if !newsTestConfig(DashboardNewsConfig{ImageModelEnabled: true}).NewsImageModelEnabled() {
		t.Error("image_model_enabled: true returned false")
	}

	if got := nilCfg.NewsImageModel(); got != defaultNewsImageModel {
		t.Errorf("nil Config NewsImageModel() = %q, want %q", got, defaultNewsImageModel)
	}
	if got := newsTestConfig(DashboardNewsConfig{ImageModel: "  "}).NewsImageModel(); got != defaultNewsImageModel {
		t.Errorf("whitespace image_model = %q, want the default %q", got, defaultNewsImageModel)
	}
	if got := newsTestConfig(DashboardNewsConfig{ImageModel: " imagen-4 "}).NewsImageModel(); got != "imagen-4" {
		t.Errorf("image_model = %q, want the trimmed imagen-4", got)
	}

	if got := nilCfg.NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Errorf("nil Config NewsImageModelSpendLimitUSD() = %v, want %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	if got := newsTestConfig(DashboardNewsConfig{}).NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Errorf("spend limit 0 = %v, want the default %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	if got := newsTestConfig(DashboardNewsConfig{ImageModelSpendLimitUSD: -1}).NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Errorf("negative spend limit = %v, want the default %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	if got := newsTestConfig(DashboardNewsConfig{ImageModelSpendLimitUSD: 2.5}).NewsImageModelSpendLimitUSD(); got != 2.5 {
		t.Errorf("spend limit 2.5 = %v, want 2.5", got)
	}

	if got := newsTestConfig(DashboardNewsConfig{}).NewsImageModelCostPerImageUSD(); got != defaultNewsImageModelCostPerImage {
		t.Errorf("NewsImageModelCostPerImageUSD() = %v, want %v", got, defaultNewsImageModelCostPerImage)
	}
}

// TestNewsImageModelEndpoint covers the endpoint resolution: a nil Config, a
// named gateway (with its endpoint trimmed and its key resolved), the legacy
// litellm block synthesized as the default gateway, and a name that matches
// no gateway (empty endpoint, the name echoed back so the dialog can say it).
func TestNewsImageModelEndpoint(t *testing.T) {
	var nilCfg *Config
	if endpoint, key, gw := nilCfg.NewsImageModelEndpoint(); endpoint != "" || key != "" || gw != "" {
		t.Errorf("nil Config NewsImageModelEndpoint() = %q, %q, %q, want all empty", endpoint, key, gw)
	}

	t.Run("named gateway", func(t *testing.T) {
		t.Setenv("NEWS_IMG_TEST_KEY", "sk-images")
		cfg := &Config{
			Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageModelGateway: " images "}},
			Governor: GovernorConfig{
				AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
					Gateways: []GatewayConfig{
						{Name: "other", Endpoint: "https://other.example.com"},
						{Name: "images", Kind: GatewayKindLiteLLM, Endpoint: " https://img.example.com/v1 ", APIKeyEnv: "NEWS_IMG_TEST_KEY"},
					},
				},
			},
		}
		endpoint, key, gw := cfg.NewsImageModelEndpoint()
		if endpoint != "https://img.example.com/v1" {
			t.Errorf("endpoint = %q, want the trimmed gateway endpoint", endpoint)
		}
		if key != "sk-images" {
			t.Errorf("apiKey = %q, want the gateway env key", key)
		}
		if gw != "images" {
			t.Errorf("gatewayName = %q, want images", gw)
		}
	})

	t.Run("legacy litellm block as the default", func(t *testing.T) {
		t.Setenv("NEWS_LITELLM_TEST_KEY", "sk-litellm")
		cfg := &Config{
			Dashboard: DashboardConfig{News: DashboardNewsConfig{}},
			Governor: GovernorConfig{
				AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
					LiteLLM: LiteLLMConfig{
						Endpoint:  "https://litellm.example.com",
						APIKeyEnv: "NEWS_LITELLM_TEST_KEY",
					},
				},
			},
		}
		endpoint, key, gw := cfg.NewsImageModelEndpoint()
		if endpoint != "https://litellm.example.com" {
			t.Errorf("endpoint = %q, want the litellm endpoint", endpoint)
		}
		if key != "sk-litellm" {
			t.Errorf("apiKey = %q, want the litellm env key", key)
		}
		if gw != "litellm" {
			t.Errorf("gatewayName = %q, want litellm", gw)
		}
	})

	t.Run("gateway name that matches nothing", func(t *testing.T) {
		cfg := &Config{
			Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageModelGateway: "missing"}},
			Governor: GovernorConfig{
				AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
					Gateways: []GatewayConfig{{Name: "other", Endpoint: "https://other.example.com"}},
				},
			},
		}
		endpoint, key, gw := cfg.NewsImageModelEndpoint()
		if endpoint != "" || key != "" {
			t.Errorf("unmatched name resolved an endpoint %q / key %q, want empty", endpoint, key)
		}
		if gw != "missing" {
			t.Errorf("gatewayName = %q, want the configured name echoed back", gw)
		}
	})

	t.Run("nothing configured", func(t *testing.T) {
		cfg := newsTestConfig(DashboardNewsConfig{})
		if endpoint, key, gw := cfg.NewsImageModelEndpoint(); endpoint != "" || key != "" || gw != "" {
			t.Errorf("no gateways NewsImageModelEndpoint() = %q, %q, %q, want all empty", endpoint, key, gw)
		}
	})
}
