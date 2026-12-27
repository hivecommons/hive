package config

import "testing"

func TestCloseOnVerifiedReportEnabled(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		set  *bool
		want bool
	}{{nil, DefaultCloseOnVerifiedReport}, {&on, true}, {&off, false}} {
		if got := (HubConfig{CloseOnVerifiedReport: tc.set}).CloseOnVerifiedReportEnabled(); got != tc.want {
			t.Errorf("set %v = %v, want %v", tc.set, got, tc.want)
		}
	}
	if !DefaultCloseOnVerifiedReport {
		t.Fatal("the default is documented as on")
	}
}
