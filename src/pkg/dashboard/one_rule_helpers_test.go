package dashboard

import "github.com/hivecommons/hive/pkg/config"

// upstreamOfTheOneRule switches decisions.one_rule off on a test server. It
// is for a test that covers a derivation upstream of the one rule for asking
// a person (hivecommons/hive#27691): what the row resolver, the early-stage
// rule or a decision offering concludes before stageTrackerApplyAskPolicy has
// the last word. What a row reads with the rule on is covered in
// stage_tracker_ask_policy_test.go.
func upstreamOfTheOneRule(s *Server) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	s.deps.Config.Decisions.OneRule = &config.OneRuleConfig{Mode: config.OneRuleModeOff}
}

// testConfigForAskPolicy is a configuration with the one rule enforced. The
// default is report, which changes no row.
func testConfigForAskPolicy() *config.Config {
	cfg := &config.Config{}
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: config.OneRuleModeEnforce}
	return cfg
}
