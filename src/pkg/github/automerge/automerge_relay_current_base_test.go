package automerge

// The merge relay and auto_merge.require_current_base. On 2026-12-27 the
// relay merged a trusted author's pull request whose head was 15 commits
// behind v6, while the sweep was holding the same head for a base refresh.
// The merged tree had never been tested and v6 turned red.

import (
	"context"
	"strings"
	"testing"
)

func TestRelayMergeRefusalRequiresTheCurrentBase(t *testing.T) {
	const trustedLogin = "operator"
	cases := []struct {
		name         string
		author       string
		optIn        bool
		laneOff      bool
		behindBy     int
		wantRefused  bool
		wantCompares int
	}{
		{name: "hive-authored head behind the base is refused", author: testHiveAppBotLogin, optIn: true, behindBy: 15, wantRefused: true, wantCompares: 1},
		{name: "trusted author head behind the base is refused", author: trustedLogin, optIn: true, behindBy: 15, wantRefused: true, wantCompares: 1},
		{name: "hive-authored head on the current base passes", author: testHiveAppBotLogin, optIn: true, wantCompares: 1},
		{name: "trusted author head on the current base passes", author: trustedLogin, optIn: true, wantCompares: 1},
		{name: "hive-authored head passes with the setting off", author: testHiveAppBotLogin, behindBy: 15},
		{name: "trusted author head passes with the setting off", author: trustedLogin, behindBy: 15},
		{name: "hive-authored head passes when no lane would refresh it", author: testHiveAppBotLogin, optIn: true, laneOff: true, behindBy: 15},
		{name: "trusted author head passes when no lane would refresh it", author: trustedLogin, optIn: true, laneOff: true, behindBy: 15},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.author = tc.author
			fx.baseRef = "main"
			fx.behindBy = tc.behindBy
			engine, _ := relayGateEngine(t, &fx, defaultContributorLanePolicy(), Options{
				RequireCurrentBase: func(repo string) bool {
					return tc.optIn && strings.EqualFold(repo, "acme/widget")
				},
				TrustedAuthorPolicy: func() TrustedAuthorPolicy {
					return TrustedAuthorPolicy{Enabled: !tc.laneOff, RequireRole: "merger"}
				},
				TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
					return TrustedAuthorDecision{Allowed: login == trustedLogin && requireRole == "merger", Role: "owner"}
				},
			})
			if !tc.laneOff {
				t.Cleanup(engine.markSelfAuthoredLaneRunning())
			}

			refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if tc.wantRefused {
				for _, want := range []string{RelayMergeRefusalPrefix, "@" + tc.author, ": behind (", "auto_merge.require_current_base"} {
					if !strings.Contains(refusal, want) {
						t.Fatalf("the relay lets a head 15 commits behind the base merge: refusal %q does not name %q", refusal, want)
					}
				}
			} else if refusal != "" {
				t.Fatalf("refusal = %q, want none", refusal)
			}
			if fx.compares != tc.wantCompares || fx.updates != 0 || fx.merges != 0 {
				t.Fatalf("compares, updates, merges = %d, %d, %d; want %d, 0, 0", fx.compares, fx.updates, fx.merges, tc.wantCompares)
			}
		})
	}
}
