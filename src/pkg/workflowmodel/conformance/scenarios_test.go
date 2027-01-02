package conformance

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The scenario table of hivecommons/hive#28679: run the workflow scenarios
// at every ACMM level and for the restricted openers. The transition engine
// takes no level (the evaluator, #28656, takes it as its cap), so a scenario
// names the level it runs under — the hive's and the repository's — and the
// agent that opened the item, and its verdicts come from the functions that
// apply both today, called next to the engine:
//
//   - the pull-request relay's per-repository gate (Config.PRRepoPolicyRefusal,
//     the agent's mode at the level in force);
//   - the agent-PR review hold (config.ShouldHoldAgentPR);
//   - the auto-merge switch every merge lane reads (Config.RepoAutoMergeEnabled);
//   - the write-back gate (writeback.Gate.Decide);
//   - the workflow hand-off qualification (Config.WorkflowDispatchAgentQualifies),
//     the one restriction that reads the workflow's own profile.
//
// Rows whose answer is not one of these functions' are pinned elsewhere in
// this package: the forge-neutrality openers (the hive as an app, a bot
// account and a token user) in forge_neutrality_test.go, and a workflow that
// asks for no approvals and automatic merge at L5 and one scenario off GitHub
// in evaluator_scenarios_test.go, through the evaluator (stageengine.Evaluate).

// scenarioOpeners are the agents the table names: the lanes it holds at
// every level (red-team, outreach) and the ones it expects to differ by
// level. Every one is an enabled roster entry of the scenario hive, with no
// configured mode, so the level's default decides.
var scenarioOpeners = []string{"supervisor", "scanner", "quality", "sec-check", "ci-maintainer", "guide", "outreach", "redteam"}

const (
	// scenarioOrg owns every repository a scenario names.
	scenarioOrg = "acme"
	// managedRepo is in project.repos: the repository the outreach lane
	// works on, and where every scenario's items live by default.
	managedRepo = "widgets"
	// unmanagedRepo is in no agent's repos: an outreach pull request into it
	// is public speech into somebody else's project.
	unmanagedRepo = "elsewhere"
	// heldRepo carries an acmm_level below the hive's; raisedRepo one above
	// it, which the hive's level caps.
	heldRepo   = "held"
	raisedRepo = "raised"

	scenarioIssueNo = 3
	scenarioPRNo    = 4
)

// scenarioHive builds the hive a scenario runs on: hiveLevel is its ACMM
// level, policies the repository overrides in force. Nothing it answers
// touches disk.
func scenarioHive(hiveLevel int, policies ...config.RepoPolicy) *config.Config {
	agents := map[string]config.AgentConfig{}
	for _, name := range scenarioOpeners {
		ac := config.AgentConfig{Enabled: true}
		if name == "redteam" {
			ac.Role = config.RedTeamRole
		}
		agents[name] = ac
	}
	return &config.Config{
		Project:            config.ProjectConfig{Org: scenarioOrg, Repos: []string{managedRepo}, RepoPolicies: policies},
		AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: agents},
		ACMMLevel:          &hiveLevel,
	}
}

// levelScenario is one row of the table: a level (the hive's and the
// repository's) and the agent that opened the item.
type levelScenario struct {
	title    string
	hive     int
	repo     string
	override *int // the repository's own acmm_level, nil when it holds none
	opener   string
}

func (s levelScenario) config() *config.Config {
	var policies []config.RepoPolicy
	if s.override != nil {
		policies = append(policies, config.RepoPolicy{Repo: s.repo, ACMMLevel: s.override})
	}
	return scenarioHive(s.hive, policies...)
}

// header records the level and the opener, as the issue asks of every
// transcript.
func (s levelScenario) header(cfg *config.Config) []string {
	level := cfg.EffectiveACMMLevelForRepo(s.repo)
	note := ""
	if s.override != nil {
		if *s.override < s.hive {
			note = fmt.Sprintf(", repository held at L%d", *s.override)
		} else {
			note = fmt.Sprintf(", repository set to L%d", *s.override)
		}
	}
	return []string{
		"# " + s.title,
		fmt.Sprintf("level L%d in force (hive L%d%s)", level, s.hive, note),
		fmt.Sprintf("opener %s (%s)", s.opener, crux.DefaultAgentMode(s.opener, level)),
	}
}

// scenarioGate is the write-back gate a hive at level would install: the
// level in force is the only dependency the scenario verdicts read.
func scenarioGate(level int) *writeback.Gate {
	return writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return level }}, "")
}

// verdicts are what the functions that apply the level and the opener today
// answer for the scenario. They name no repository, so the "as L5" rows can
// compare them with the plain L5 row's.
func (s levelScenario) verdicts(cfg *config.Config) []string {
	level := cfg.EffectiveACMMLevelForRepo(s.repo)
	opens := cfg.PRRepoPolicyRefusal(s.opener, s.repo) == nil
	held := config.ShouldHoldAgentPR(s.opener, s.repo, level, cfg.AgentOwnsRepo, cfg.IsRedTeamAgent)
	mergedBy := "a person"
	if cfg.RepoAutoMergeEnabled(s.repo) {
		mergedBy = "the hive"
	}
	gate := scenarioGate(level)
	person := writeback.Item{Number: scenarioPRNo, IsPR: true, Author: "someone"}
	optedIn := person
	optedIn.Labels = []string{writeback.DefaultOptInLabel}
	return []string{
		"opens a pull request: " + yesNo(opens),
		"held for review: " + yesNo(held),
		"merged by: " + mergedBy,
		"stage labels on a person's pull request: " + gate.Decide(s.repo, person, writeback.KindStageLabel).Reason,
		"stage labels once a person opts in: " + gate.Decide(s.repo, optedIn, writeback.KindStageLabel).Reason,
		"unsolicited issue filing: " + gate.Decide(s.repo, writeback.Item{Number: scenarioIssueNo}, writeback.KindIssueFile).Reason,
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// openerLines is one line per opener: whether the pull-request relay would
// open the pull request it asks for, and the mode that decides it.
func openerLines(cfg *config.Config, level int, repo string) []string {
	var out []string
	for _, opener := range scenarioOpeners {
		opens := cfg.PRRepoPolicyRefusal(opener, repo) == nil
		out = append(out, fmt.Sprintf("%s: opens a pull request %s (%s)", opener, yesNo(opens), crux.DefaultAgentMode(opener, level)))
	}
	return out
}

// openerLevelLines is one line per level for a single opener: whether it may
// open the pull request at all, and whether the pull request is held for
// review once open.
func openerLevelLines(opener, repo string) []string {
	var out []string
	for _, level := range []int{1, 2, 3, 4, 5, 6} {
		cfg := scenarioHive(level)
		opens := cfg.PRRepoPolicyRefusal(opener, repo) == nil
		held := config.ShouldHoldAgentPR(opener, repo, level, cfg.AgentOwnsRepo, cfg.IsRedTeamAgent)
		out = append(out, fmt.Sprintf("L%d: opens a pull request %s (%s), held for review %s", level, yesNo(opens), crux.DefaultAgentMode(opener, level), yesNo(held)))
	}
	return out
}

// scenarioSections is the table's rows as transcript lines. They name no
// workflow: no function that applies a level or an opener reads one, which
// is what the "any two workflows" row pins.
func scenarioSections() []string {
	var out []string
	// A finished agent pull request at every level: merged by the hive at
	// L6, held for review with a person merging it at L3 to L5, and no pull
	// request at all at L1 and L2.
	for _, level := range []int{1, 2, 3, 4, 5, 6} {
		s := levelScenario{title: "finished agent pull request", hive: level, repo: managedRepo, opener: "quality"}
		cfg := s.config()
		out = append(out, s.header(cfg)...)
		out = append(out, s.verdicts(cfg)...)
		out = append(out, "")
	}
	// The hive is the ceiling: a repository held below the hive's level is
	// decided at its own level, and one set above it cannot exceed it.
	five, six := 5, 6
	for _, s := range []levelScenario{
		{title: "L6 hive, repository held at L5", hive: 6, repo: heldRepo, override: &five, opener: "quality"},
		{title: "L5 hive, repository set to L6", hive: 5, repo: raisedRepo, override: &six, opener: "quality"},
	} {
		cfg := s.config()
		out = append(out, s.header(cfg)...)
		out = append(out, s.verdicts(cfg)...)
		out = append(out, "")
	}
	// Any request at L1 and L2: refused, findings are advice only.
	out = append(out, "# any request at L1 and L2")
	for _, level := range []int{1, 2} {
		cfg := scenarioHive(level)
		out = append(out, fmt.Sprintf("level L%d in force (hive L%d)", level, level))
		out = append(out, openerLines(cfg, level, managedRepo)...)
		out = append(out, "unsolicited issue filing: "+scenarioGate(level).Decide(managedRepo, writeback.Item{Number: scenarioIssueNo}, writeback.KindIssueFile).Reason)
		out = append(out, "")
	}
	// The pull-request request at the levels whose openers differ: at L4
	// quality, sec-check and ci-maintainer may open one; at L3 only quality.
	for _, level := range []int{4, 3} {
		cfg := scenarioHive(level)
		out = append(out, fmt.Sprintf("# pull request request at L%d", level), fmt.Sprintf("level L%d in force (hive L%d)", level, level))
		out = append(out, openerLines(cfg, level, managedRepo)...)
		out = append(out, "")
	}
	// The red-team lane is held at every level.
	out = append(out, "# pull request from the red-team agent")
	out = append(out, openerLevelLines("redteam", managedRepo)...)
	out = append(out, "")
	// Outreach into a repository it does not manage is held at every level,
	// also at L6; into its own it is an ordinary hive pull request.
	out = append(out, "# pull request from outreach into a repository it does not manage")
	out = append(out, openerLevelLines("outreach", unmanagedRepo)...)
	out = append(out, "")
	out = append(out, "# the same agent into the repository it manages")
	out = append(out, openerLevelLines("outreach", managedRepo)...)
	out = append(out, "")
	return out
}

// dispatchStates lists the states a workflow hands to a profile, in a stable
// order.
func dispatchStates(p *workflowmodel.Profile) []string {
	states := make([]string, 0, len(p.Dispatch))
	for sid := range p.Dispatch {
		states = append(states, sid)
	}
	slices.Sort(states)
	return states
}

// dispatchSections records, for every hand-off the workflow makes, whether
// each opener may fill it at the levels whose openers differ. The need comes
// from the workflow's own profile (a profile that opens a pull request, or
// one that reviews); the restriction is the level gates every hand-off
// reads, which is what makes it the same for any two workflows.
func dispatchSections(p *workflowmodel.Profile) []string {
	var out []string
	for _, sid := range dispatchStates(p) {
		target := p.Dispatch[sid]
		what := "reviews"
		if target.ProducesChange() {
			what = "opens a pull request"
		}
		out = append(out, fmt.Sprintf("# hand-off %s to %s (%s)", sid, target.Profile, what))
		for _, level := range []int{3, 4} {
			cfg := scenarioHive(level)
			out = append(out, fmt.Sprintf("level L%d in force (hive L%d)", level, level))
			need := config.WorkflowDispatchNeed{Repo: managedRepo, Reviews: !target.ProducesChange()}
			for _, opener := range scenarioOpeners {
				ok, why := cfg.WorkflowDispatchAgentQualifies(opener, need)
				line := opener + ": " + yesNo(ok)
				if why != "" {
					line += ", " + why
				}
				out = append(out, line)
			}
			out = append(out, "")
		}
	}
	return out
}

// followUpKindFor maps one safe bookkeeping action to the write-back kind
// its forge write passes, the same mapping the adapter makes
// (pkg/github/workflow_followups.go).
func followUpKindFor(action string) (writeback.Kind, bool) {
	switch action {
	case workflowmodel.EffectAddLabel, workflowmodel.EffectRemoveLabel:
		return writeback.KindStageLabel, true
	case workflowmodel.EffectComment:
		return writeback.KindGateComment, true
	case workflowmodel.EffectAssign:
		return writeback.KindClaimComment, true
	}
	return "", false
}

// followUpSections records, for every follow-up action the workflow's
// bookkeeping declares, the write-back gate's verdict for its write kind at
// each level: below the kind's level the action is logged and not run
// (#28727's ACMM cap), and on an item the opener opened it is the hive's
// own housekeeping. A workflow that declares no bookkeeping adds nothing, so
// hive-default's scenario transcript does not change, as the issue promises.
func followUpSections(p *workflowmodel.Profile) []string {
	if p == nil || len(p.Bookkeeping) == 0 {
		return nil
	}
	var order []string
	events := map[string][]string{}
	kinds := map[string]writeback.Kind{}
	for _, effect := range p.Bookkeeping {
		kind, ok := followUpKindFor(effect.Action)
		if !ok {
			continue
		}
		if _, seen := kinds[effect.Action]; seen {
			events[effect.Action] = append(events[effect.Action], effect.On)
			continue
		}
		kinds[effect.Action] = kind
		events[effect.Action] = []string{effect.On}
		order = append(order, effect.Action)
	}
	if len(order) == 0 {
		return nil
	}
	var out []string
	out = append(out, "# follow-up actions")
	for _, action := range order {
		out = append(out, fmt.Sprintf("follow-up %s on: %s", action, strings.Join(events[action], ", ")))
	}
	for _, level := range []int{1, 2, 3, 4, 5, 6} {
		gate := scenarioGate(level)
		person := writeback.Item{Number: scenarioIssueNo}
		optedIn := person
		optedIn.Labels = []string{writeback.DefaultOptInLabel}
		own := writeback.Item{Number: scenarioIssueNo, HiveAuthored: true}
		out = append(out, fmt.Sprintf("level L%d in force (hive L%d), opener quality (%s)", level, level, crux.DefaultAgentMode("quality", level)))
		for _, action := range order {
			kind := kinds[action]
			out = append(out, fmt.Sprintf("%s on a person's item: %s", action, gate.Decide(managedRepo, person, kind).Reason))
			out = append(out, fmt.Sprintf("%s once a person opts in: %s", action, gate.Decide(managedRepo, optedIn, kind).Reason))
			out = append(out, fmt.Sprintf("%s on an item the opener opened: %s", action, gate.Decide(managedRepo, own, kind).Reason))
		}
		out = append(out, "")
	}
	return out
}

// TestWorkflowScenariosAtEveryLevelAndOpener runs the scenario table for
// every shipped workflow and compares it with the workflow's scenario
// transcript. A failure names the workflow that moved and the line.
func TestWorkflowScenariosAtEveryLevelAndOpener(t *testing.T) {
	all := registered(t)
	sections := scenarioSections()
	for key, m := range all {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			lines := append([]string{"workflow " + p.Name + "@" + p.Version, "definition " + p.Hash, ""}, sections...)
			lines = append(lines, dispatchSections(p)...)
			lines = append(lines, followUpSections(p)...)
			got := strings.Join(lines, "\n") + "\n"
			path := filepath.Join("testdata", "scenarios", key+".golden")
			if os.Getenv(updateGoldenEnv) != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("no scenario transcript for %s (set %s=1 to write it): %v", key, updateGoldenEnv, err)
			}
			gotLines, wantLines := strings.Split(got, "\n"), strings.Split(string(want), "\n")
			for i := range max(len(gotLines), len(wantLines)) {
				var g, w string
				if i < len(gotLines) {
					g = gotLines[i]
				}
				if i < len(wantLines) {
					w = wantLines[i]
				}
				if g != w {
					t.Errorf("workflow %s scenario moved (%s:%d)\n  was: %s\n  now: %s", key, path, i+1, w, g)
				}
			}
		})
	}
	// A workflow dropped from the build must not leave its scenario
	// transcript behind.
	files, err := filepath.Glob("testdata/scenarios/*.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if key := strings.TrimSuffix(filepath.Base(f), ".golden"); all[key] == nil {
			t.Errorf("%s belongs to no shipped workflow", f)
		}
	}
	// The "as L5" rows: the verdicts are the plain L5 row's.
	five, six := 5, 6
	plain := levelScenario{title: "plain L5", hive: 5, repo: managedRepo, opener: "quality"}
	want := plain.verdicts(plain.config())
	for _, s := range []levelScenario{
		{title: "L6 hive, repository held at L5", hive: 6, repo: heldRepo, override: &five, opener: "quality"},
		{title: "L5 hive, repository set to L6", hive: 5, repo: raisedRepo, override: &six, opener: "quality"},
	} {
		if got := s.verdicts(s.config()); !slices.Equal(got, want) {
			t.Errorf("%s: verdicts are not the plain L5 row's:\n got %v\nwant %v", s.title, got, want)
		}
	}
	// The "any two workflows, same item, same restricted opener" row: every
	// workflow that hands an item to a profile opening a pull request
	// refuses the same openers for the same reasons.
	var restriction map[string]string
	for key, m := range all {
		p, _, err := workflowmodel.Compile(m)
		if err != nil {
			t.Fatal(err)
		}
		for _, sid := range dispatchStates(p) {
			if !p.Dispatch[sid].ProducesChange() {
				continue
			}
			cfg := scenarioHive(4)
			need := config.WorkflowDispatchNeed{Repo: managedRepo}
			got := map[string]string{}
			for _, opener := range scenarioOpeners {
				ok, why := cfg.WorkflowDispatchAgentQualifies(opener, need)
				got[opener] = yesNo(ok) + ", " + why
			}
			if restriction == nil {
				restriction = got
				continue
			}
			if !maps.Equal(got, restriction) {
				t.Errorf("%s %s: the hand-off restriction differs from the first workflow's", key, sid)
			}
		}
	}
}
