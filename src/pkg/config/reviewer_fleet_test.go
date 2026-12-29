package config

import "testing"

func TestReviewerFleetDefaultsAndValidation(t *testing.T) {
	var f ReviewerFleetConfig
	if !f.On() || f.EffectiveMinScanners() != DefaultReviewerFleetMinScanners ||
		f.EffectiveMaxSharePercent() != DefaultReviewerFleetMaxSharePercent || f.EffectiveCheckEvery() != DefaultReviewerFleetCheckEvery {
		t.Fatalf("zero value is not the documented default: %+v", f)
	}
	off := false
	if (ReviewerFleetConfig{Enabled: &off}).On() {
		t.Fatal("enabled: false is on")
	}
	for _, bad := range []ReviewerFleetConfig{{MinScanners: -1}, {MaxSharePercent: 101}, {MaxSharePercent: -1}, {CheckEvery: "soon"}, {CheckEvery: "0s"}} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
