package governor

import (
	"testing"

	"github.com/hivecommons/hive/crux"
)

// The governor re-declares crux's kick-outcome kinds because the strings
// cross the seam at cmd/hive; a renamed kind in crux must fail here instead of
// silently disabling the rekick cooldown.
func TestKickOutcomeKindsMatchCrux(t *testing.T) {
	for _, c := range []struct{ name, gov, cx string }{
		{"question", KickOutcomeQuestion, crux.KickOutcomeQuestion},
		{"stand-down", KickOutcomeStandDown, crux.KickOutcomeStandDown},
		{"no-op", KickOutcomeNoOp, crux.KickOutcomeNoOp},
		{"ended", KickOutcomeEnded, crux.KickOutcomeEnded},
	} {
		if c.gov != c.cx {
			t.Errorf("%s: governor %q != crux %q", c.name, c.gov, c.cx)
		}
	}
}
