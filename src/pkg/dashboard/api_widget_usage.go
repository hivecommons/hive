package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/rotation"
)

// Mini remaining-usage horseshoes for the focused desktop widgets (RFC #22969
// S-51 follow-up). The cost and governor panels each carry a bounded row of
// provider "% left" readings, drawn from the same headroom source and dial
// selection the Overview's "Usage left" gauge uses. Provider label and % left
// only — never a token, a raw limit or an account identifier.

// widgetUsageReading is one provider's remaining share for the cost and
// governor widgets' mini horseshoe row: a short provider label and the rounded
// 0-100 % left. It never carries a token, a raw limit or an account identifier.
type widgetUsageReading struct {
	Provider string `json:"provider"`
	PctLeft  int    `json:"pctLeft"`
}

// headroomProviders returns the last-known per-provider headroom from the same
// source GET /api/providers/headroom prefers: the rotation manager, else the
// publish-only headroom publisher. Nil deps or both disabled yields nil.
func (s *Server) headroomProviders() []rotation.Headroom {
	if s.deps == nil {
		return nil
	}
	if !headroomReporterDisabled(s.deps.RotationMgr) {
		return s.deps.RotationMgr.HeadroomResponse().Providers
	}
	if !headroomReporterDisabled(s.deps.HeadroomPublisher) {
		return s.deps.HeadroomPublisher.HeadroomResponse().Providers
	}
	return nil
}

// widgetUsageReadings serves the bounded per-provider "% left" row the cost and
// governor widgets draw as mini horseshoes. It reads the same headroom source
// GET /api/providers/headroom uses and keeps the one provider total the
// Overview's "Usage left" dials show (widgetUsagePctForProvider), capped at
// widgetUsageMaxProviders providers that actually have a reading.
func (s *Server) widgetUsageReadings() []widgetUsageReading {
	out := []widgetUsageReading{}
	for _, h := range s.headroomProviders() {
		pct, ok := widgetUsagePctForProvider(h)
		if !ok {
			continue
		}
		out = append(out, widgetUsageReading{Provider: widgetUsageProviderLabel(h.Provider), PctLeft: pct})
		if len(out) >= widgetUsageMaxProviders {
			break
		}
	}
	return out
}

// widgetUsagePctForProvider picks the one provider total the Overview dials
// show: the all-models weekly limit first, Copilot's premium requests as the
// fallback, else the longest remaining window. A model-specific (scoped) limit
// is never used. ok=false when the provider has no usable window.
func widgetUsagePctForProvider(h rotation.Headroom) (int, bool) {
	var allModelsWeekly, premium, longest *rotation.LimitWindow
	for i := range h.Limits {
		l := &h.Limits[i]
		kind := strings.ToLower(strings.TrimSpace(l.Kind))
		// Paid credit pools and prepaid balances are not plan limits.
		if kind == "credits" || kind == "balance" {
			continue
		}
		if widgetUsageScopedWindow(l) {
			continue
		}
		if allModelsWeekly == nil && (kind == "weekly" || kind == "weekly_all" || kind == "seven_day") {
			allModelsWeekly = l
		}
		if premium == nil && l.ID == "premium_interactions" {
			premium = l
		}
		if longest == nil || l.DurationMins > longest.DurationMins {
			longest = l
		}
	}
	pick := allModelsWeekly
	if pick == nil {
		pick = premium
	}
	if pick == nil {
		pick = longest
	}
	if pick == nil {
		return 0, false
	}
	return widgetClampPct(pick.PctRemaining), true
}

// widgetUsageScopedWindow reports whether a limit counts only some models — a
// weekly_scoped kind, or a weekly/seven_day window scoped by Scope or by a
// model-suffixed id (seven_day_<model>, weekly_<model>). The all-models
// weekly window (aka seven_day_all) is not scoped.
func widgetUsageScopedWindow(l *rotation.LimitWindow) bool {
	kind := strings.ToLower(strings.TrimSpace(l.Kind))
	if kind == "weekly_scoped" {
		return true
	}
	if kind != "weekly" && kind != "seven_day" {
		return false
	}
	if len(l.Scope) > 0 {
		return true
	}
	id := strings.ToLower(l.ID)
	if id == "weekly_all" || id == "seven_day_all" {
		return false
	}
	return strings.HasPrefix(id, "seven_day_") || strings.HasPrefix(id, "weekly_")
}

// widgetClampPct clamps a reading to the 0-100 share the horseshoe draws.
func widgetClampPct(pct int) int {
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// widgetUsageProviderLabel maps a rotation provider id to the short label the
// dashboard's usage gauges show. An unknown id passes through unchanged.
func widgetUsageProviderLabel(id string) string {
	switch id {
	case "anthropic":
		return "Claude"
	case "github":
		return "Copilot"
	case "openai":
		return "Codex"
	case "google":
		return "Gemini"
	case "aws-kiro":
		return "Kiro"
	case "deepseek":
		return "DeepSeek"
	}
	return id
}
