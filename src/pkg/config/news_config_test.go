package config

import (
	"testing"
	"time"
)

func TestNewsImageModelSettings(t *testing.T) {
	var cfg *Config
	for _, defaults := range []*Config{cfg, {}} {
		if defaults.NewsImageModelEnabled() || defaults.NewsImageModel() != "gpt-image-1" ||
			defaults.NewsImageModelSpendLimitUSD() != 0.50 || defaults.NewsImageModelCostPerImageUSD() != 0.04 {
			t.Fatal("expected image generation to default to off, with the standard model and budget")
		}
	}

	cfg = &Config{}
	cfg.Dashboard.News = DashboardNewsConfig{
		ImageModelEnabled:       true,
		ImageModel:              " custom-image-model ",
		ImageModelSpendLimitUSD: 1.25,
	}
	if !cfg.NewsImageModelEnabled() || cfg.NewsImageModel() != "custom-image-model" ||
		cfg.NewsImageModelSpendLimitUSD() != 1.25 {
		t.Fatal("expected the configured image generation settings")
	}
}

func TestNewsImageModelEndpoint(t *testing.T) {
	t.Setenv("HIVE_TEST_NEWS_IMAGE_KEY", "test-key")
	var cfg *Config
	if endpoint, key, name := cfg.NewsImageModelEndpoint(); endpoint != "" || key != "" || name != "" {
		t.Fatal("expected no route without configuration")
	}

	cfg = &Config{}
	cfg.Governor.Gateways = []GatewayConfig{
		{Name: "default", Endpoint: "https://default.example"},
		{Name: "images", Endpoint: " https://images.example ", APIKeyEnv: "HIVE_TEST_NEWS_IMAGE_KEY"},
	}
	cfg.Dashboard.News.ImageModelGateway = " images "
	if endpoint, key, name := cfg.NewsImageModelEndpoint(); endpoint != "https://images.example" || key != "test-key" || name != "images" {
		t.Fatalf("expected the selected image gateway, got endpoint %q and name %q", endpoint, name)
	}

	cfg.Dashboard.News.ImageModelGateway = " missing "
	if endpoint, key, name := cfg.NewsImageModelEndpoint(); endpoint != "" || key != "" || name != "missing" {
		t.Fatalf("expected an unresolved named gateway, got endpoint %q and name %q", endpoint, name)
	}

	cfg.Dashboard.News.ImageModelGateway = ""
	if endpoint, _, name := cfg.NewsImageModelEndpoint(); endpoint != "https://default.example" || name != "default" {
		t.Fatalf("expected the default gateway, got endpoint %q and name %q", endpoint, name)
	}
}

func TestNewsEditionSettings(t *testing.T) {
	var cfg *Config
	if cfg.NewsEnabled() || cfg.NewsPublishAt() != 6*time.Hour || cfg.NewsWindow() != 24*time.Hour {
		t.Fatal("expected the default edition schedule with no config")
	}
	if got := cfg.NewsShownSections(); got != (NewsSections{Highlights: true, Themes: true, Projects: true}) {
		t.Fatalf("default sections = %+v, want all sections", got)
	}
	if count, perImage, total := cfg.NewsImageLimits(); count != 5 || perImage != 2<<20 || total != 256<<20 {
		t.Fatalf("default image limits = %d, %d, %d", count, perImage, total)
	}

	off := false
	cfg = &Config{}
	cfg.Dashboard.News = DashboardNewsConfig{
		Enabled: &off, PublishAt: " 14:30 ", WindowH: 200,
		ImagesPerEdition: -1, ImageMaxMB: 3, ImagesTotalMB: 32,
		ShowThemes: &off,
	}
	if cfg.NewsEnabled() || cfg.NewsPublishAt() != 14*time.Hour+30*time.Minute || cfg.NewsWindow() != 168*time.Hour {
		t.Fatal("expected the configured publish time and a window capped at seven days")
	}
	if got := cfg.NewsShownSections(); got != (NewsSections{Highlights: true, Projects: true}) {
		t.Fatalf("configured sections = %+v, want highlights and projects", got)
	}
	if count, perImage, total := cfg.NewsImageLimits(); count != 0 || perImage != 3<<20 || total != 32<<20 {
		t.Fatalf("configured image limits = %d, %d, %d", count, perImage, total)
	}

	cfg.Dashboard.News.PublishAt = "25:00"
	if got := cfg.NewsPublishAt(); got != 6*time.Hour {
		t.Fatalf("invalid publish time fell back to %v, want 06:00", got)
	}
}
