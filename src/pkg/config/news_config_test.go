package config

import (
	"testing"
	"time"
)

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

func TestNewsOtherSettings(t *testing.T) {
	var nilCfg *Config
	if nilCfg.NewsEnabled() {
		t.Error("nil config NewsEnabled() = true, want false")
	}
	if got := nilCfg.NewsPublishAt(); got != defaultNewsPublishAt {
		t.Errorf("nil NewsPublishAt() = %v, want %v", got, defaultNewsPublishAt)
	}
	if got := nilCfg.NewsWindow(); got != 24*time.Hour {
		t.Errorf("nil NewsWindow() = %v, want 24h", got)
	}
	if sec := nilCfg.NewsShownSections(); !sec.Highlights || !sec.Themes || !sec.Projects {
		t.Errorf("nil NewsShownSections() = %+v, want all true", sec)
	}

	f := false
	cfg := &Config{Dashboard: DashboardConfig{News: DashboardNewsConfig{
		Enabled:          &f,
		PublishAt:        "08:30",
		WindowH:          200,
		ImagesPerEdition: -1,
		ImageMaxMB:       5,
		ImagesTotalMB:    64,
		ShowHighlights:   &f,
	}}}
	if cfg.NewsEnabled() {
		t.Error("disabled NewsEnabled() = true, want false")
	}
	if got := cfg.NewsPublishAt(); got != 8*time.Hour+30*time.Minute {
		t.Errorf("NewsPublishAt() = %v, want 8h30m", got)
	}
	if got := cfg.NewsWindow(); got != time.Duration(MaxNewsWindowH)*time.Hour {
		t.Errorf("clamped NewsWindow() = %v, want %dh", got, MaxNewsWindowH)
	}
	if sec := cfg.NewsShownSections(); sec.Highlights || !sec.Themes || !sec.Projects {
		t.Errorf("NewsShownSections() = %+v, want Highlights=false", sec)
	}
	per, maxB, totalB := cfg.NewsImageLimits()
	if per != 0 || maxB != 5*bytesPerMB || totalB != 64*bytesPerMB {
		t.Errorf("NewsImageLimits() = (%d, %d, %d)", per, maxB, totalB)
	}
}
