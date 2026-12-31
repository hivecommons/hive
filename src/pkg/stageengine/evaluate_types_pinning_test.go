package stageengine_test

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// TestShouldHoldOpenerMatchesConfigHoldDecider pins ShouldHoldOpener to
// config.ShouldHoldAgentPR, the decider the relay consults when it opens a
// pull request (hivecommons/hive#28656): for every hive opener the verdict
// evaluator's cap must hold exactly the heads the label writer holds, or the
// two surfaces would disagree on live rows. It lives in the external test
// package because pkg/config imports this package, so an internal test file
// could not import it back.
func TestShouldHoldOpenerMatchesConfigHoldDecider(t *testing.T) {
	// alwaysHold models the relay's wiring of the red-team hold
	// (config's IsRedTeamAgent, keyed by role or base name; here by name).
	redTeam := func(agent string) bool {
		return strings.EqualFold(strings.TrimSpace(agent), config.RedTeamRole)
	}
	owns := func(ownRepo bool) func(agent, repo string) bool {
		return func(_, _ string) bool { return ownRepo }
	}
	for level := 1; level <= 6; level++ {
		for _, agent := range []string{"scanner", "outreach", "redteam"} {
			for _, ownRepo := range []bool{true, false} {
				cap := stageengine.Cap{
					Level:  level,
					Opener: stageengine.Opener{Class: stageengine.OpenerHive, Agent: agent, Trusted: true, OwnsRepo: ownRepo},
				}
				want := config.ShouldHoldAgentPR(agent, "acme/widgets", level, owns(ownRepo), redTeam)
				if got := stageengine.ShouldHoldOpener(cap); got != want {
					t.Fatalf("level=%d agent=%q ownsRepo=%v: ShouldHoldOpener=%v, config.ShouldHoldAgentPR=%v",
						level, agent, ownRepo, got, want)
				}
			}
		}
	}
}
