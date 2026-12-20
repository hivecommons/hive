package config

import (
	"fmt"
	"time"
)

// hub.rework_accept_window_s — the rework call's acceptance window.
//
// When an item's PR has failed CI or had changes requested at its current head,
// the hub offers the rework to the claim holder for this long (claims_rework.go).
// The holder accepts by renewing or re-claiming the item through the ordinary
// claim paths; if no claim lands inside the window the hub releases the claim
// through the ledger's revision-guarded release, whether or not the holder is
// still connected. The window is deliberately short: the operator's rule is
// that an online holder that does not take the call must not keep the item off
// other workers' boards.
const (
	// DefaultReworkAcceptWindow is the window when hub.rework_accept_window_s
	// is unset: 60 seconds, the operator's stated rule.
	DefaultReworkAcceptWindow = 60 * time.Second

	// MinReworkAcceptWindow is the documented floor. Below it a relay or agent
	// cannot reliably see the call, renew a claim and have the renewal land
	// before the sweep would release — the window would be a coin flip.
	MinReworkAcceptWindow = 15 * time.Second

	// MaxReworkAcceptWindow is the documented ceiling. Above it the rule stops
	// behaving like a rework call and becomes another hours-long hold, which is
	// exactly the behaviour it exists to end.
	MaxReworkAcceptWindow = 10 * time.Minute

	// reworkAcceptWindowDisabled is the explicit opt-out: a configured 0.
	reworkAcceptWindowDisabled = 0
)

// EffectiveReworkAcceptWindow resolves hub.rework_accept_window_s: nil means
// DefaultReworkAcceptWindow, an explicit 0 means the rule is off, and any other
// value is clamped into [MinReworkAcceptWindow, MaxReworkAcceptWindow] so a
// hand-edited config can never produce an unusable window at runtime.
func (h HubConfig) EffectiveReworkAcceptWindow() time.Duration {
	if h.ReworkAcceptWindowS == nil {
		return DefaultReworkAcceptWindow
	}
	if *h.ReworkAcceptWindowS == reworkAcceptWindowDisabled {
		return 0
	}
	d := time.Duration(*h.ReworkAcceptWindowS) * time.Second
	if d < MinReworkAcceptWindow {
		return MinReworkAcceptWindow
	}
	if d > MaxReworkAcceptWindow {
		return MaxReworkAcceptWindow
	}
	return d
}

// ValidateReworkAcceptWindow rejects a configured window outside the documented
// floor and ceiling, or a negative value. The explicit 0 opt-out is valid.
func (h HubConfig) ValidateReworkAcceptWindow() error {
	if h.ReworkAcceptWindowS == nil || *h.ReworkAcceptWindowS == reworkAcceptWindowDisabled {
		return nil
	}
	d := time.Duration(*h.ReworkAcceptWindowS) * time.Second
	if *h.ReworkAcceptWindowS < 0 {
		return fmt.Errorf("hub.rework_accept_window_s must not be negative (got %d; use 0 to turn the rework call off)", *h.ReworkAcceptWindowS)
	}
	if d < MinReworkAcceptWindow || d > MaxReworkAcceptWindow {
		return fmt.Errorf("hub.rework_accept_window_s must be between %s and %s (got %s)",
			MinReworkAcceptWindow, MaxReworkAcceptWindow, d)
	}
	return nil
}
