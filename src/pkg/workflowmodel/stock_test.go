package workflowmodel

import "testing"

func TestProfileIsStock(t *testing.T) {
	var nilProfile *Profile
	for _, tc := range []struct {
		name string
		p    *Profile
		want bool
	}{
		{"nil", nilProfile, false},
		{"stock", &Profile{Name: StockName}, true},
		{"copy under another name", &Profile{Name: "bluefin-default"}, false},
	} {
		if got := tc.p.IsStock(); got != tc.want {
			t.Errorf("%s: IsStock() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
