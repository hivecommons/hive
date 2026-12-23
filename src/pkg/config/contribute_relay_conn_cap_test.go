package config

import "testing"

func TestEffectiveMaxRelayConnections(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   int
		want int
	}{
		{"unset uses the default", 0, DefaultMaxRelayConnections},
		{"negative uses the default", -3, DefaultMaxRelayConnections},
		{"explicit value", 120, 120},
		{"below the default is kept", 10, 10},
		{"ceiling kept", MaxMaxRelayConnections, MaxMaxRelayConnections},
		{"above the ceiling clamps", MaxMaxRelayConnections + 1, MaxMaxRelayConnections},
	} {
		got := ContributeConfig{MaxRelayConnections: tc.in}.EffectiveMaxRelayConnections()
		if got != tc.want {
			t.Errorf("%s: EffectiveMaxRelayConnections() = %d, want %d", tc.name, got, tc.want)
		}
	}
	if DefaultMaxRelayConnections != 50 {
		t.Errorf("DefaultMaxRelayConnections = %d, want 50 (the cap before it was configurable)", DefaultMaxRelayConnections)
	}
}
