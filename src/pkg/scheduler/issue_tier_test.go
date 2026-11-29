package scheduler

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuetier"
	"github.com/hivecommons/hive/pkg/policies"
	"github.com/hivecommons/hive/pkg/standby"
)

// issues.write_for_floor_tier adds the "write this issue for a <tier> model"
// block to ${WRITING_GUIDE}, which every default filing policy renders ahead
// of its body template. These drive the real embedded quality-full.md through
// substituteTemplate, the path a kick takes.

const issueTierHeader = "WRITE EACH ISSUE FOR A "

func issueTierKick(t *testing.T, on bool, guide string, resolver *issuetier.Resolver, cfgOut **config.Config) string {
	t.Helper()
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Name: "widgets", Repos: []string{"widgets"}, WritingGuide: guide},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"quality": {Role: "quality"}},
		},
		Issues: config.IssuesConfig{WriteForFloorTier: on},
	}
	if cfgOut != nil {
		*cfgOut = cfg
	}
	s := New(cfg, slog.Default())
	if resolver != nil {
		s.SetIssueTierResolver(resolver)
	}
	data, err := policies.DefaultPolicies.ReadFile("defaults/quality-full.md")
	if err != nil {
		t.Fatalf("read embedded quality-full.md: %v", err)
	}
	out, _ := s.substituteTemplateWithPolicy(string(data), nil, "quality", nil)
	return out
}

func TestKick_IssueTierGuidanceOnlyWhenTheSwitchIsOn(t *testing.T) {
	off := issueTierKick(t, false, "", nil, nil)
	if strings.Contains(off, issueTierHeader) || strings.Contains(off, "write_for_floor_tier") {
		t.Fatal("with the switch off the kick must carry no tier block")
	}

	on := issueTierKick(t, true, "", nil, nil)
	at := strings.Index(on, issueTierHeader+"T3 MODEL")
	if at < 0 {
		t.Fatalf("with the switch on, no contributor data and no lane floor the block must write for T3:\n%s", on)
	}
	bodyAt := strings.Index(on, `--body "## Finding`)
	if bodyAt < 0 {
		t.Fatal("quality-full.md no longer carries its issue body template; update this test's anchor")
	}
	if at > bodyAt {
		t.Fatalf("the tier block (at %d) must precede the body template (at %d)", at, bodyAt)
	}
	if strings.Count(on, issueTierHeader) != 1 {
		t.Fatalf("the block must appear once, got %d", strings.Count(on, issueTierHeader))
	}
	if strings.Contains(on, "${WRITING_GUIDE}") {
		t.Fatal("${WRITING_GUIDE} was left literal")
	}
}

func TestKick_IssueTierGuidanceNamesTheResolvedTier(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var cfg *config.Config
	resolver := issuetier.New(issuetier.Options{
		Config: func() *config.Config { return cfg },
		Floor: func(_ *config.Config, lane string) standby.Tier {
			if lane == "quality" {
				return standby.T2
			}
			return standby.TierUnknown
		},
		Observations: func() ([]standby.TierObservation, bool) {
			return []standby.TierObservation{{Tier: standby.T1, At: now}, {Tier: standby.T3, At: now.Add(-time.Hour)}}, true
		},
		Now: func() time.Time { return now },
	})
	out := issueTierKick(t, true, "", resolver, &cfg)
	if !strings.Contains(out, issueTierHeader+"T2 MODEL") {
		t.Fatalf("a T3 run on a lane with a configured T2 floor must write for T2:\n%s", out)
	}
	if !strings.Contains(out, "For a T2 model") || strings.Contains(out, "For a T3 model") {
		t.Fatal("the block must carry the T2 scaling line only")
	}
}

func TestKick_IssueTierGuidanceFollowsTheOwnersGuide(t *testing.T) {
	out := issueTierKick(t, true, "Short sentences.", nil, nil)
	guideAt := strings.Index(out, "WRITING GUIDE (set by this hive's owner")
	tierAt := strings.Index(out, issueTierHeader)
	if guideAt < 0 || tierAt < 0 || guideAt > tierAt {
		t.Fatalf("want the owner's guide (at %d) then the tier block (at %d)", guideAt, tierAt)
	}
}
