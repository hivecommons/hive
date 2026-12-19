package config

import (
	"strings"
	"testing"
	"time"
)

// hub.rework_accept_window_s: the default is the operator's 60s, the documented
// floor and ceiling are enforced at validation, and the explicit 0 opt-out is
// valid.
func TestReworkAcceptWindow_EffectiveAndValidation(t *testing.T) {
	ptr := func(n int) *int { return &n }

	cases := []struct {
		name    string
		value   *int
		want    time.Duration
		wantErr bool
	}{
		{name: "unset uses the 60s default", value: nil, want: DefaultReworkAcceptWindow},
		{name: "explicit 60s", value: ptr(60), want: 60 * time.Second},
		{name: "explicit 0 turns the rule off", value: ptr(0), want: 0},
		{name: "floor is accepted", value: ptr(int(MinReworkAcceptWindow / time.Second)), want: MinReworkAcceptWindow},
		{name: "ceiling is accepted", value: ptr(int(MaxReworkAcceptWindow / time.Second)), want: MaxReworkAcceptWindow},
		{name: "below floor is rejected and clamped", value: ptr(1), want: MinReworkAcceptWindow, wantErr: true},
		{name: "above ceiling is rejected and clamped", value: ptr(3600), want: MaxReworkAcceptWindow, wantErr: true},
		{name: "negative is rejected and clamped", value: ptr(-5), want: MinReworkAcceptWindow, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := HubConfig{ReworkAcceptWindowS: tc.value}
			if got := h.EffectiveReworkAcceptWindow(); got != tc.want {
				t.Fatalf("EffectiveReworkAcceptWindow() = %v, want %v", got, tc.want)
			}
			err := h.ValidateReworkAcceptWindow()
			if tc.wantErr {
				if err == nil {
					t.Fatal("ValidateReworkAcceptWindow() = nil, want an error")
				}
				if !strings.Contains(err.Error(), "hub.rework_accept_window_s") {
					t.Fatalf("validation error does not name the field: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateReworkAcceptWindow() = %v, want nil", err)
			}
		})
	}
}
