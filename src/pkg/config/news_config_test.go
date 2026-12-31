package config

import (
	"testing"
	"time"
)

// The dashboard.news accessors (hivecommons/hive#28901, #28916) apply their
// documented defaults on a nil or zero-valued config, so a hive that never
// writes a news block still gets a working Hive News section. These cases pin
// every default and every explicit override, including the clamps. They also
// keep pkg/config above its 90% coverage floor: news_config.go arrived from
// v6 with no in-package tests (hivecommons/hive#29253), and the gate scores
// this package in-package only.

func TestNewsEnabled(t *testing.T) {
	if (*Config)(nil).NewsEnabled() {
		t.Fatal("nil config must not enable the news section")
	}
	on, off := true, false
	cases := []struct {
		name string
		cfg  *Config
		want bool
	}{
		{"nil pointer means off", nil, false},
		{"unset means on", &Config{}, true},
		{"explicit nil means on", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{Enabled: nil}}}, true},
		{"explicit true", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{Enabled: &on}}}, true},
		{"explicit false", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{Enabled: &off}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.NewsEnabled(); got != tc.want {
				t.Fatalf("NewsEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewsShownSections(t *testing.T) {
	no := false
	all := NewsSections{Highlights: true, Themes: true, Projects: true}
	cases := []struct {
		name string
		cfg  *Config
		want NewsSections
	}{
		{"nil config shows everything", nil, all},
		{"unset flags show everything", &Config{}, all},
		{"one flag off hides only that part", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{
			ShowThemes: &no,
		}}}, NewsSections{Highlights: true, Themes: false, Projects: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.NewsShownSections()
			if got != tc.want {
				t.Fatalf("NewsShownSections() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseNewsPublishAt(t *testing.T) {
	if at, err := ParseNewsPublishAt("06:00"); err != nil || at != 6*time.Hour {
		t.Fatalf("ParseNewsPublishAt(\"06:00\") = %v, %v; want 6h, nil", at, err)
	}
	if at, err := ParseNewsPublishAt(" 23:45\t"); err != nil || at != 23*time.Hour+45*time.Minute {
		t.Fatalf("ParseNewsPublishAt(\" 23:45\\t\") = %v, %v; want 23h45m, nil", at, err)
	}
	for _, bad := range []string{"", "25:00", "noon", "12:00:00"} {
		if at, err := ParseNewsPublishAt(bad); err == nil {
			t.Fatalf("ParseNewsPublishAt(%q) = %v, nil; want an error", bad, at)
		}
	}
}

func TestNewsPublishAtEffective(t *testing.T) {
	if at := (*Config)(nil).NewsPublishAt(); at != defaultNewsPublishAt {
		t.Fatalf("nil config publish time = %v, want the default %v", at, defaultNewsPublishAt)
	}
	c := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{PublishAt: "08:30"}}}
	if at := c.NewsPublishAt(); at != 8*time.Hour+30*time.Minute {
		t.Fatalf("NewsPublishAt() = %v, want 8h30m", at)
	}
	c.Dashboard.News.PublishAt = "not a time"
	if at := c.NewsPublishAt(); at != defaultNewsPublishAt {
		t.Fatalf("invalid publish time fell back to %v, want the default %v", at, defaultNewsPublishAt)
	}
}

func TestNewsWindow(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want time.Duration
	}{
		{"nil config uses the default day", nil, 24 * time.Hour},
		{"zero window uses the default day", &Config{}, 24 * time.Hour},
		{"explicit window is kept", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{WindowH: 48}}}, 48 * time.Hour},
		{"window clamps at the seven-day maximum", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{WindowH: 500}}}, time.Duration(MaxNewsWindowH) * time.Hour},
		{"negative window uses the default day", &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{WindowH: -3}}}, 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.NewsWindow(); got != tc.want {
				t.Fatalf("NewsWindow() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewsImageLimits(t *testing.T) {
	mb := int64(1 << 20)
	cases := []struct {
		name                 string
		cfg                  *Config
		perEdition           int
		maxBytes, totalBytes int64
	}{
		{"nil config uses the defaults", nil, 5, 2 * mb, 256 * mb},
		{"zero values use the defaults", &Config{}, 5, 2 * mb, 256 * mb},
		{
			"explicit limits are kept",
			&Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{ImagesPerEdition: 3, ImageMaxMB: 1, ImagesTotalMB: 10}}},
			3, mb, 10 * mb,
		},
		{
			"negative per-edition count turns real pictures off",
			&Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{ImagesPerEdition: -1}}},
			0, 2 * mb, 256 * mb,
		},
		{
			"negative sizes fall back to the defaults",
			&Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageMaxMB: -4, ImagesTotalMB: -4}}},
			5, 2 * mb, 256 * mb,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			per, one, all := tc.cfg.NewsImageLimits()
			if per != tc.perEdition || one != tc.maxBytes || all != tc.totalBytes {
				t.Fatalf("NewsImageLimits() = %d, %d, %d; want %d, %d, %d", per, one, all, tc.perEdition, tc.maxBytes, tc.totalBytes)
			}
		})
	}
}

func TestNewsImageModelSettings(t *testing.T) {
	if (*Config)(nil).NewsImageModelEnabled() {
		t.Fatal("nil config must not enable the image model")
	}
	c := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageModelEnabled: true}}}
	if !c.NewsImageModelEnabled() {
		t.Fatal("ImageModelEnabled must report true")
	}
	if got := c.NewsImageModel(); got != defaultNewsImageModel {
		t.Fatalf("empty model = %q, want the default %q", got, defaultNewsImageModel)
	}
	c.Dashboard.News.ImageModel = "  imagen-4  "
	if got := c.NewsImageModel(); got != "imagen-4" {
		t.Fatalf("NewsImageModel() = %q, want the trimmed imagen-4", got)
	}
	if got := (*Config)(nil).NewsImageModel(); got != defaultNewsImageModel {
		t.Fatalf("nil config model = %q, want the default %q", got, defaultNewsImageModel)
	}
	if got := c.NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Fatalf("zero spend limit = %v, want the default %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	c.Dashboard.News.ImageModelSpendLimitUSD = 2.5
	if got := c.NewsImageModelSpendLimitUSD(); got != 2.5 {
		t.Fatalf("NewsImageModelSpendLimitUSD() = %v, want 2.5", got)
	}
	if got := (*Config)(nil).NewsImageModelSpendLimitUSD(); got != defaultNewsImageModelSpendLimitUSD {
		t.Fatalf("nil config spend limit = %v, want the default %v", got, defaultNewsImageModelSpendLimitUSD)
	}
	if got := c.NewsImageModelCostPerImageUSD(); got != defaultNewsImageModelCostPerImage {
		t.Fatalf("NewsImageModelCostPerImageUSD() = %v, want the flat %v", got, defaultNewsImageModelCostPerImage)
	}
}

func TestNewsImageModelEndpoint(t *testing.T) {
	endpoint, key, gateway := (*Config)(nil).NewsImageModelEndpoint()
	if endpoint != "" || key != "" || gateway != "" {
		t.Fatalf("nil config endpoint = %q, %q, %q; want all empty", endpoint, key, gateway)
	}

	// A named gateway resolves to its own endpoint and name.
	c := &Config{
		Governor: GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
			Gateways: []GatewayConfig{{Name: "images", Kind: GatewayKindLiteLLM, Endpoint: " http://images.local "}},
		}},
		Dashboard: DashboardConfig{News: DashboardNewsConfig{ImageModelGateway: "IMAGES"}},
	}
	endpoint, key, gateway = c.NewsImageModelEndpoint()
	if endpoint != "http://images.local" || key != "" || gateway != "images" {
		t.Fatalf("named gateway endpoint = %q, %q, %q; want http://images.local, \"\", images", endpoint, key, gateway)
	}

	// With no gateway named and none configured, the legacy LiteLLM block is
	// the endpoint.
	c = &Config{
		Governor: GovernorConfig{AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
			LiteLLM: LiteLLMConfig{Endpoint: " http://litellm.local "},
		}},
	}
	endpoint, key, gateway = c.NewsImageModelEndpoint()
	if endpoint != "http://litellm.local" || key != "" || gateway != "litellm" {
		t.Fatalf("litellm endpoint = %q, %q, %q; want http://litellm.local, \"\", litellm", endpoint, key, gateway)
	}

	// A gateway name that resolves to nothing is reported back unchanged, with
	// no endpoint: the caller must refuse to guess.
	c.Dashboard.News.ImageModelGateway = "missing"
	endpoint, key, gateway = c.NewsImageModelEndpoint()
	if endpoint != "" || key != "" || gateway != "missing" {
		t.Fatalf("unresolved gateway endpoint = %q, %q, %q; want \"\", \"\", missing", endpoint, key, gateway)
	}
}

func TestNewsModelSettings(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.NewsModelDailyTokens(); got != defaultNewsModelDailyTokens {
		t.Errorf("nil config NewsModelDailyTokens() = %d, want %d", got, defaultNewsModelDailyTokens)
	}
	if nilCfg.NewsModelWritesPrivate() {
		t.Error("nil config NewsModelWritesPrivate() = true, want false")
	}

	zero := &Config{}
	if got := zero.NewsModelDailyTokens(); got != defaultNewsModelDailyTokens {
		t.Errorf("zero NewsModelDailyTokens() = %d, want %d", got, defaultNewsModelDailyTokens)
	}
	if zero.NewsModelWritesPrivate() {
		t.Error("default NewsModelWritesPrivate() = true, want false")
	}

	off := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{ModelDailyTokens: -1}}}
	if got := off.NewsModelDailyTokens(); got != 0 {
		t.Errorf("negative NewsModelDailyTokens() = %d, want 0", got)
	}

	custom := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{
		ModelDailyTokens:   5000,
		ModelWritesPrivate: true,
	}}}
	if got := custom.NewsModelDailyTokens(); got != 5000 {
		t.Errorf("custom NewsModelDailyTokens() = %d, want 5000", got)
	}
	if !custom.NewsModelWritesPrivate() {
		t.Error("custom NewsModelWritesPrivate() = false, want true")
	}
}
