package dashboard

import (
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func currentRunConfig(backend, model, effort, prewalk, advisor string) RunConfig {
	return RunConfig{
		Version:        runConfigVersion,
		Backend:        backend,
		ExecutorModel:  model,
		ExecutorEffort: effort,
		Prewalk:        RunConfigRole{State: prewalk},
		Advisor:        RunConfigRole{State: advisor},
	}.finalize()
}

func TestFoldModelSpellingFoldsOnlyDigitDashesAndCase(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"claude-sonnet-5-5", "claude-sonnet-5.5"},
		{"Claude-Sonnet-5.5", "claude-sonnet-5.5"},
		{"claude-sonnet-5-5:128k", "claude-sonnet-5.5:128k"},
		{"anthropic/claude-opus-5-5", "anthropic/claude-opus-5.5"},
		// A digit at the end of a non-version segment is not a version
		// segment: qwen4-35b keeps its dash.
		{"qwen4-35b-a3b", "qwen4-35b-a3b"},
		{"gpt-5.1-codex-max", "gpt-5.1-codex-max"},
		// Trailing punctuation and quantization suffixes (#24041).
		{"gpt-6.2-sol.", "gpt-6.2-sol"},
		{"ornith-1.5-35b-a3b-gguf-q6-k", "ornith-1.5-35b-a3b"},
		{"ornith-1.5-35b-a3b-gguf", "ornith-1.5-35b-a3b"},
		{"ornith-1.5-35b-a3b-g6-k", "ornith-1.5-35b-a3b"},
		{"ornith-1.5-35b-a3b-gguf-q4_k_m", "ornith-1.5-35b-a3b"},
		{"ornith-1.5-35b-gguf-q6-k", "ornith-1.5-35b"},
		{"some-model-m", "some-model-m"},
	} {
		if got := foldModelSpelling(tc.in); got != tc.want {
			t.Errorf("foldModelSpelling(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGroupedRunConfigMergesSpellingVariantsOnly(t *testing.T) {
	legacyDash := legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-sonnet-5-5"})
	legacyDot := legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-sonnet-5.5"})
	if legacyDash.ID == legacyDot.ID {
		t.Fatalf("stored legacy IDs already equal: %s", legacyDash.ID)
	}
	if dash, dot := groupedRunConfig(legacyDash), groupedRunConfig(legacyDot); dash.ID != dot.ID {
		t.Errorf("spelling variants stayed split: %s vs %s", dash.ID, dot.ID)
	}

	// Quantization and trailing-dot spellings of one local model share a
	// grouped row (#24041); the spelling missing its a3b segment does not,
	// because no rule may invent the dropped segment.
	quant := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "omp", Model: "ornith-1.5-35b-a3b-gguf-q6-k"}))
	for _, spelling := range []string{
		"ornith-1.5-35b-a3b-gguf",
		"ornith-1.5-35b-a3b-g6-k",
		"ornith-1.5-35b-a3b",
	} {
		if got := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "omp", Model: spelling})); got.ID != quant.ID {
			t.Errorf("quant spelling %q stayed split from %q", spelling, quant.ExecutorModel)
		}
	}
	if missing := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "omp", Model: "ornith-1.5-35b-gguf-q6-k"})); missing.ID == quant.ID {
		t.Errorf("spelling missing a3b folded into the a3b row")
	}
	if dot := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "omp", Model: "gpt-6.2-sol."})); dot.ExecutorModel != "gpt-6.2-sol" {
		t.Errorf("trailing-dot executor = %q, want gpt-6.2-sol", dot.ExecutorModel)
	}

	base := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-sonnet-5.5"}))
	tagged := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-sonnet-5.5:128k"}))
	if base.ID == tagged.ID {
		t.Error("context tag no longer part of the configuration identity")
	}
	prefixed := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "anthropic/claude-sonnet-5.5"}))
	if base.ID == prefixed.ID {
		t.Error("provider-routing prefix no longer part of the configuration identity")
	}
}

func TestGroupedRunConfigMergesLegacyNonOMPRolesUnreported(t *testing.T) {
	legacy := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-opus-5-5", Effort: "default"}))
	current := groupedRunConfig(currentRunConfig("claude", "claude-opus-5.5", "default", runRoleStateUnreported, runRoleStateUnreported))
	if legacy.ID != current.ID {
		t.Errorf("legacy and current role-less claude rows stayed split: %s vs %s", legacy.ID, current.ID)
	}
	if legacy.Legacy || legacy.Mode != runModeUnreported {
		t.Errorf("grouped legacy claude row = legacy %v mode %q, want roles not reported", legacy.Legacy, legacy.Mode)
	}
	if !strings.Contains(legacy.ConfigLabel(), "roles: not reported") {
		t.Errorf("grouped legacy claude label = %q", legacy.ConfigLabel())
	}

	// omp reports roles: a legacy omp view that lacks them is a real gap and
	// must stay separate from an unreported current row.
	legacyOMP := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "omp", Model: "claude-opus-5-5", Effort: "medium"}))
	currentOMP := groupedRunConfig(currentRunConfig("omp", "claude-opus-5.5", "medium", runRoleStateUnreported, runRoleStateUnreported))
	if legacyOMP.ID == currentOMP.ID || !legacyOMP.Legacy || legacyOMP.Mode != runModeUnknown {
		t.Errorf("legacy omp row did not stay separate: %+v vs %+v", legacyOMP, currentOMP)
	}

	// A legacy view that names an advisor carries evidence the current
	// "roles not reported" row does not; it stays its own row.
	advised := groupedRunConfig(legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-opus-5-5", AdvisorModel: "claude-sonnet-4-5"}))
	if advised.ID == current.ID || !advised.Legacy {
		t.Errorf("advisor-naming legacy row folded into roles-not-reported: %+v", advised)
	}
}

func TestAggregateWallConfigStatsMergesSpellingVariants(t *testing.T) {
	recs := []TaskRunRecord{
		{Backend: "claude", Model: "claude-sonnet-5-5", Outcome: outcomeCompleted},
		{Backend: "claude", Model: "claude-sonnet-5.5", Outcome: outcomeCompleted},
	}
	configs := aggregateWallConfigStats(recs)
	if len(configs) != 1 {
		t.Fatalf("configuration rows = %d, want the one grouped row: %+v", len(configs), configs)
	}
	row := configs[0]
	if row.Runs != 2 || row.Legacy {
		t.Errorf("grouped row = runs %d legacy %v, want 2 and current", row.Runs, row.Legacy)
	}
	if !strings.Contains(row.Configuration, "roles: not reported") {
		t.Errorf("grouped label = %q, want roles: not reported", row.Configuration)
	}
}

func TestPrRunConfigGroupsSpellingAndLegacyRows(t *testing.T) {
	dash := prRunConfig(ghpkg.PullRequest{HiveAttributed: true, HiveBackend: "claude", HiveModel: "claude-sonnet-5-5"}, nil)
	dot := prRunConfig(ghpkg.PullRequest{HiveAttributed: true, HiveBackend: "claude", HiveModel: "claude-sonnet-5.5"}, nil)
	if dash.ID != dot.ID {
		t.Errorf("PR trailers with spelling variants stayed split: %s vs %s", dash.ID, dot.ID)
	}
	// The raw trailer config still names the spelling the PR carried.
	raw := prRunConfigRaw(ghpkg.PullRequest{HiveAttributed: true, HiveBackend: "claude", HiveModel: "claude-sonnet-5-5"}, nil)
	if raw.ExecutorModel != "claude-sonnet-5-5" {
		t.Errorf("raw trailer config lost its spelling: %q", raw.ExecutorModel)
	}
}

// Two CLIs of one model are one summary row (#24297): the heading is the
// model, the CLIs are named on the row and in its breakdown, and the merged
// spellings stay on the row.
func TestGovernorSummaryHeadingNamesCLIAndMergedSpellings(t *testing.T) {
	config := func(heading, cli string, spellings []string) governorPRModelConfiguration {
		c := summaryConfig("solo", 6, 6, 0)
		c.Heading, c.CLI, c.ModelSpellings = heading, cli, spellings
		return c
	}
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{{
		Model: "claude-opus-5.5",
		Configurations: []governorPRModelConfiguration{
			config("claude-opus-5.5 · claude", "claude", []string{"claude-opus-5-5", "claude-opus-5.5"}),
			config("claude-opus-5.5 · copilot", "copilot", nil),
		},
	}}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	if len(got.Rows) != 1 {
		t.Fatalf("rows = %d, want one row for the model", len(got.Rows))
	}
	r := got.Rows[0]
	if r.Heading != "claude-opus-5.5" || r.CLI != "claude, copilot" || r.PRs != 12 {
		t.Errorf("row = heading %q cli %q prs %d", r.Heading, r.CLI, r.PRs)
	}
	headings := map[string]bool{}
	for _, b := range r.Breakdown {
		headings[b.Heading] = true
	}
	if !headings["claude-opus-5.5 · claude"] || !headings["claude-opus-5.5 · copilot"] {
		t.Errorf("breakdown headings = %v, want the CLI in each", headings)
	}
	if spellings := r.ModelSpellings; len(spellings) != 2 || spellings[0] != "claude-opus-5-5" {
		t.Errorf("merged spellings = %v", spellings)
	}
}

func TestDisambiguateGovernorConfigHeadingsShowsDifferingField(t *testing.T) {
	configs := []governorPRModelConfiguration{
		{Heading: "claude-opus-5.5 · omp", ConfigID: "rc1-a", Mode: "prewalk", headingDetail: "prewalk gpt-6 (max)"},
		{Heading: "claude-opus-5.5 · omp", ConfigID: "rc1-b", Mode: "prewalk", headingDetail: "prewalk gpt-6.1 (max)"},
	}
	disambiguateGovernorConfigHeadings(configs)
	if configs[0].Heading == configs[1].Heading {
		t.Fatalf("look-alike headings stayed equal: %q", configs[0].Heading)
	}
	if !strings.Contains(configs[0].Heading, "prewalk gpt-6 (max)") || !strings.Contains(configs[1].Heading, "prewalk gpt-6.1 (max)") {
		t.Errorf("headings do not name the differing role: %q / %q", configs[0].Heading, configs[1].Heading)
	}
}
