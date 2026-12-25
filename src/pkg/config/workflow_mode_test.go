package config

import "testing"

func TestEffectiveWorkflowMode(t *testing.T) {
	for in, want := range map[string]string{
		"": WorkflowModeDetailed, "detailed": WorkflowModeDetailed, "nonsense": WorkflowModeDetailed,
		"simple": WorkflowModeSimple, " Simple ": WorkflowModeSimple,
	} {
		if got := (HubConfig{WorkflowMode: in}).EffectiveWorkflowMode(); got != want {
			t.Errorf("EffectiveWorkflowMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOfferView(t *testing.T) {
	cfg := &Config{}
	if cfg.OfferView() != cfg {
		t.Fatal("detailed mode must read the config itself")
	}
	cfg.Hub.WorkflowMode = WorkflowModeSimple
	takeover := false
	cfg.Contribute.ReworkTakeover = &takeover
	view := cfg.OfferView()
	if view.Contribute.ContributorRoundRobinEnabled() || view.AutoMerge.PROverlap.OutsideTrainsFirstEnabled() {
		t.Error("simple mode must switch the round-robin and the merge train front wait off")
	}
	if !view.Contribute.ReworkTakeoverEnabled() || !view.Contribute.HiveAuthoredReworkEnabled() {
		t.Error("simple mode must offer every pull request's rework to any worker")
	}
	if cfg.Contribute.ReworkTakeoverEnabled() || !cfg.Contribute.ContributorRoundRobinEnabled() {
		t.Error("the view must not change the stored settings")
	}
	if (*Config)(nil).OfferView() != nil {
		t.Error("a nil config has no view")
	}
}

func TestSimpleParkedFixEnabled(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		mode string
		set  *bool
		want bool
	}{
		{WorkflowModeSimple, nil, DefaultSimpleParkedFix},
		{WorkflowModeSimple, &on, true},
		{WorkflowModeSimple, &off, false},
		{WorkflowModeDetailed, nil, false},
		{WorkflowModeDetailed, &on, false},
	} {
		if got := (HubConfig{WorkflowMode: tc.mode, SimpleParkedFix: tc.set}).SimpleParkedFixEnabled(); got != tc.want {
			t.Errorf("mode %q set %v = %v, want %v", tc.mode, tc.set, got, tc.want)
		}
	}
}
