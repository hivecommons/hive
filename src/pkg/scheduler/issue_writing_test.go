package scheduler

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issuewriting"
	"github.com/hivecommons/hive/pkg/policies"
	"github.com/hivecommons/hive/pkg/promptsrc"
)

// issues.write_for_floor_tier adds the issue-writing block to
// ${WRITING_GUIDE}, which every default filing policy renders ahead of its
// body template. These drive the real embedded quality-full.md through
// substituteTemplate, the path a kick takes.

const issueWritingHeader = "WRITE EACH ISSUE FOR THE WEAKEST MODEL CONTRIBUTORS USE"

func issueWritingKick(t *testing.T, on bool, guide string, resolver *issuewriting.Resolver) string {
	t.Helper()
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Name: "widgets", Repos: []string{"widgets"}, WritingGuide: guide},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"quality": {Role: "quality"}},
		},
		Issues: config.IssuesConfig{WriteForFloorTier: on},
	}
	s := New(cfg, slog.Default())
	if resolver != nil {
		s.SetIssueWritingResolver(resolver)
	}
	data, err := policies.DefaultPolicies.ReadFile("defaults/quality-full.md")
	if err != nil {
		t.Fatalf("read embedded quality-full.md: %v", err)
	}
	out, _ := s.substituteTemplateWithPolicy(string(data), nil, "quality", nil)
	return out
}

func TestKick_IssueWritingGuidanceOnlyWhenTheSwitchIsOn(t *testing.T) {
	off := issueWritingKick(t, false, "", nil)
	if strings.Contains(off, issueWritingHeader) || strings.Contains(off, "write_for_floor_tier") {
		t.Fatal("with the switch off the kick must carry no issue-writing block")
	}

	on := issueWritingKick(t, true, "", nil)
	at := strings.Index(on, issueWritingHeader)
	if at < 0 {
		t.Fatalf("with the switch on the kick must carry the block:\n%s", on)
	}
	if !strings.Contains(on, "The list of models contributors use is not available yet; write so a small, weak model can finish each issue on the first try.") {
		t.Fatalf("with no model list wired the block must say it is not available and ask for a small, weak model:\n%s", on)
	}
	bodyAt := strings.Index(on, `--body "## Finding`)
	if bodyAt < 0 {
		t.Fatal("quality-full.md no longer carries its issue body template; update this test's anchor")
	}
	if at > bodyAt {
		t.Fatalf("the block (at %d) must precede the body template (at %d)", at, bodyAt)
	}
	if strings.Count(on, issueWritingHeader) != 1 {
		t.Fatalf("the block must appear once, got %d", strings.Count(on, issueWritingHeader))
	}
	if strings.Contains(on, "${WRITING_GUIDE}") {
		t.Fatal("${WRITING_GUIDE} was left literal")
	}
}

func TestKick_IssueWritingGuidanceListsTheContributorModels(t *testing.T) {
	cfgOn := &config.Config{Issues: config.IssuesConfig{WriteForFloorTier: true}}
	resolver := issuewriting.New(issuewriting.Options{
		Config: func() *config.Config { return cfgOn },
		Models: func() ([]issuewriting.ModelUse, bool) {
			return []issuewriting.ModelUse{
				{Backend: "codex", Model: "small-model", Effort: "low", Runs: 3},
				{Backend: "claude", Model: "big-model", Runs: 20, VerifiedPRShare: 0.5, FailureRate: 0.1},
			}, true
		},
	})
	out := issueWritingKick(t, true, "", resolver)
	for _, want := range []string{
		"- `claude/big-model` (20 runs, 50% verified PRs, 10% failed)",
		"- `codex/small-model, low effort` (3 runs, too few to judge)",
		"Write each issue so the weakest of them can finish it on the first try.",
		"The checklist is always required, whatever the rates say.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the kick is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "No contributor runs") {
		t.Fatal("with contributor data the no-data line must not appear")
	}
}

// A known list with no runs is a zero-run window, not an unknown list.
func TestKick_IssueWritingGuidanceWithNoContributorRuns(t *testing.T) {
	cfgOn := &config.Config{Issues: config.IssuesConfig{WriteForFloorTier: true}}
	resolver := issuewriting.New(issuewriting.Options{
		Config: func() *config.Config { return cfgOn },
		Models: func() ([]issuewriting.ModelUse, bool) { return nil, true },
	})
	out := issueWritingKick(t, true, "", resolver)
	if !strings.Contains(out, "No contributor runs in the last 30 days; write so a small, weak model can finish each issue on the first try.") {
		t.Fatalf("a zero-run window must say so:\n%s", out)
	}
	if strings.Contains(out, "not available yet") {
		t.Fatal("a zero-run window is not an unknown list")
	}
}

func TestKick_IssueWritingGuidanceFollowsTheOwnersGuide(t *testing.T) {
	out := issueWritingKick(t, true, "Short sentences.", nil)
	guideAt := strings.Index(out, "WRITING GUIDE (set by this hive's owner")
	blockAt := strings.Index(out, issueWritingHeader)
	if guideAt < 0 || blockAt < 0 || guideAt > blockAt {
		t.Fatalf("want the owner's guide (at %d) then the block (at %d)", guideAt, blockAt)
	}
}

// IssueWritingAgents is exactly the set of enabled agents whose kicks carry
// the block: it walks the template chain a kick walks, and an agent whose
// template does not render ${WRITING_GUIDE}, a disabled agent and an agent
// with no template (a hardcoded kick) are not on it.
func TestIssueWritingAgentsMatchTheAgentsThatGetTheGuidance(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Name: "widgets", Repos: []string{"widgets"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"quality":       {Role: "quality", Enabled: true, KickTemplate: "quality-full.md"},
				"sec-check":     {Enabled: true, KickTemplate: "sec-check-full.md"},
				"ci-maintainer": {Enabled: true, KickTemplate: "ci-maintainer.md"},
				"architect":     {Enabled: false, KickTemplate: "architect-full.md"},
				"no-template":   {Enabled: true},
			},
		},
		Issues: config.IssuesConfig{WriteForFloorTier: true},
	}
	s := New(cfg, slog.Default())
	got := s.IssueWritingAgents()
	if want := []string{"quality", "sec-check"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("IssueWritingAgents = %v, want %v", got, want)
	}

	// The same chain, rendered as a kick renders it: the block is in the
	// kick of every listed agent and of no other enabled agent.
	listed := map[string]bool{}
	for _, name := range got {
		listed[name] = true
	}
	for name := range cfg.EnabledAgents() {
		msg, ok := s.resolveTemplatedKick(name, func(template string) (string, bool) {
			return s.substituteTemplateWithPolicy(template, &github.ActionableResult{}, name, nil)
		})
		carries := ok && strings.Contains(msg, issueWritingHeader)
		if carries != listed[name] {
			t.Errorf("%s: kick carries the block = %v, listed = %v", name, carries, listed[name])
		}
	}

	var nilScheduler *Scheduler
	if nilScheduler.IssueWritingAgents() != nil {
		t.Fatal("a nil scheduler lists no agents")
	}
}

// IssueWritingAgents is memoised, and a change to an agent's template
// settings or enablement is seen at once.
func TestIssueWritingAgentsMemoAndConfigChange(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Name: "widgets", Repos: []string{"widgets"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"quality": {Role: "quality", Enabled: true, KickTemplate: "quality-full.md"},
			},
		},
	}
	s := New(cfg, slog.Default())
	if got := s.IssueWritingAgents(); !reflect.DeepEqual(got, []string{"quality"}) {
		t.Fatalf("first = %v", got)
	}
	first := s.issueWriters.at
	s.IssueWritingAgents()
	if !s.issueWriters.at.Equal(first) {
		t.Fatal("a second call inside the TTL must be served from the memo")
	}
	// Another template: recomputed at once, not after the TTL.
	a := cfg.Agents["quality"]
	a.KickTemplate = "quality.md"
	cfg.Agents["quality"] = a
	if got := s.IssueWritingAgents(); len(got) != 0 {
		t.Fatalf("after the template changed = %v, want none", got)
	}
	// Turning an agent on is seen at once too.
	cfg.Agents["sec-check"] = config.AgentConfig{Enabled: true, KickTemplate: "sec-check-full.md"}
	if got := s.IssueWritingAgents(); !reflect.DeepEqual(got, []string{"sec-check"}) {
		t.Fatalf("after enabling sec-check = %v", got)
	}
	// The caller cannot change the memo through the returned slice.
	got := s.IssueWritingAgents()
	got[0] = "changed"
	if again := s.IssueWritingAgents(); again[0] != "sec-check" {
		t.Fatalf("the memo was changed through a returned slice: %v", again)
	}
}

// A prompt_source agent is judged without a fetch: from the resolver's cache,
// and with nothing cached by the template it falls back to.
func TestIssueWritingAgentsNeverFetchAPromptSource(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "acme", Name: "widgets", Repos: []string{"widgets"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"quality": {Role: "quality", Enabled: true, KickTemplate: "quality-full.md",
					PromptSource: &config.PromptSourceConfig{Owner: "acme", Repo: "prompts", Path: "quality.md"}},
			},
		},
	}
	s := New(cfg, slog.Default())
	fetcher := &countingPromptFetcher{body: "no guide here"}
	s.SetGitHubPromptResolver(promptsrc.NewResolver(fetcher, func(string) bool { return true }, nil))
	if got := s.IssueWritingAgents(); !reflect.DeepEqual(got, []string{"quality"}) {
		t.Fatalf("with nothing cached the fallback template decides: %v", got)
	}
	if fetcher.calls != 0 {
		t.Fatalf("IssueWritingAgents fetched the prompt source %d times, want none", fetcher.calls)
	}
}

// countingPromptFetcher is a promptsrc.Fetcher that counts its calls.
type countingPromptFetcher struct {
	body  string
	calls int
}

func (f *countingPromptFetcher) GetFileContentRef(_ context.Context, _, _, _, _ string) (string, error) {
	f.calls++
	return f.body, nil
}
