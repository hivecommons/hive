package conformance

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// githubOnlyTokens are the shapes of text only a GitHub-shaped forge
// produces: URLs, app and bot logins, check-run and run ids. A conformance
// or scenario transcript names facts and verdicts, never any of these.
var githubOnlyTokens = []string{
	"http://",
	"https://",
	"github.com",
	"[bot]",
	"github-actions",
	"/actions/runs/",
	"check_run",
	"check-run",
	"run_id",
}

// assertNoGitHubOnlyTokens fails when text names a GitHub-only token.
func assertNoGitHubOnlyTokens(t *testing.T, name, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, tok := range githubOnlyTokens {
		if strings.Contains(lower, tok) {
			t.Errorf("%s contains GitHub-only token %q", name, tok)
		}
	}
}

// TestTranscriptsHaveNoGitHubOnlyFields pins the forge-neutrality rule of
// hivecommons/hive#28679: conformance and scenario transcripts name facts and
// verdicts only, with no check-run names or ids, app logins, run ids, or URLs.
func TestTranscriptsHaveNoGitHubOnlyFields(t *testing.T) {
	for _, pattern := range []string{"testdata/*.golden", "testdata/scenarios/*.golden", "testdata/rows/*.golden"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatalf("no golden files matched %s", pattern)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			assertNoGitHubOnlyTokens(t, f, string(b))
		}
	}

	sections := scenarioSections()
	for key, m := range registered(t) {
		assertNoGitHubOnlyTokens(t, "transcript("+key+")", transcript(t, m))
		p, _, err := workflowmodel.Compile(m)
		if err != nil {
			t.Fatal(err)
		}
		lines := append([]string{"workflow " + p.Name + "@" + p.Version, "definition " + p.Hash, ""}, sections...)
		lines = append(lines, dispatchSections(p)...)
		assertNoGitHubOnlyTokens(t, "scenario("+key+")", strings.Join(lines, "\n")+"\n")
	}
}

// TestOpenedByHiveIdentityShapes runs "opened by the hive" once as an app,
// once as a bot account, and once as a token user, and checks that every
// shipped workflow and the write-back gate apply the same restriction each time.
func TestOpenedByHiveIdentityShapes(t *testing.T) {
	shapes := []struct {
		name string
		in   authorkind.Input
	}{
		{
			name: "app",
			in: authorkind.Input{
				Author:   "hive-app[bot]",
				AppLogin: "hive-app[bot]",
				Labels:   []string{"agent/quality"},
			},
		},
		{
			name: "bot-account",
			in: authorkind.Input{
				Author: "project_1_bot",
				Forge:  "gitlab",
				Labels: []string{"agent/quality"},
			},
		},
		{
			name: "token-user",
			in: authorkind.Input{
				Author: "hive-token-user",
				HiveID: "hive-1",
				Body:   "<!-- hive:origin hive=hive-1 -->",
				Labels: []string{"agent/quality"},
			},
		},
	}

	kinds := make([]authorkind.Kind, len(shapes))
	for i, sh := range shapes {
		kinds[i] = authorkind.Detect(sh.in)
		if kinds[i] != authorkind.Hive {
			t.Fatalf("%s: authorkind.Detect = %q, want %q", sh.name, kinds[i], authorkind.Hive)
		}
	}

	// Write-back gate verdicts at every level must match across all three shapes.
	for _, level := range []int{1, 2, 3, 4, 5, 6} {
		gate := scenarioGate(level)
		var baseStage, baseFile string
		for i, sh := range shapes {
			it := writeback.Item{
				Number:       scenarioPRNo,
				IsPR:         true,
				Author:       sh.in.Author,
				HiveAuthored: kinds[i] == authorkind.Hive,
			}
			gotStage := gate.Decide(managedRepo, it, writeback.KindStageLabel).Reason
			gotFile := gate.Decide(managedRepo, it, writeback.KindIssueFile).Reason
			if i == 0 {
				baseStage, baseFile = gotStage, gotFile
				continue
			}
			if gotStage != baseStage {
				t.Errorf("L%d %s stage_label reason = %q, want %q", level, sh.name, gotStage, baseStage)
			}
			if gotFile != baseFile {
				t.Errorf("L%d %s issue_file reason = %q, want %q", level, sh.name, gotFile, baseFile)
			}
		}
	}

	// Engine PR script verdicts must match across all three shapes for every shipped workflow.
	for key, m := range registered(t) {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			var baseline []string
			for i, sh := range shapes {
				got := playPRWithAuthor(t, p, stageengine.AuthorFacts{
					Login: sh.in.Author,
					Kind:  kinds[i],
					Role:  stagelabels.RoleTrusted,
				})
				if i == 0 {
					baseline = got
					continue
				}
				if !slices.Equal(got, baseline) {
					t.Errorf("%s (%s): transcript differs from %s:\n got %v\nwant %v", key, sh.name, shapes[0].name, got, baseline)
				}
			}
		})
	}
}

func playPRWithAuthor(t *testing.T, p *workflowmodel.Profile, author stageengine.AuthorFacts) []string {
	t.Helper()
	it := &item{}
	now := time.Unix(0, 0).UTC()
	engine := stageengine.New(stageengine.Options{
		Mode:        stageengine.ModeEnforce,
		Store:       stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil),
		Writer:      it,
		WorkflowFor: func(string, string) *workflowmodel.Profile { return p },
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:         func() time.Time { return now },
	})
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem},
		Open:   true,
		Author: author,
		PR:     &stageengine.PRFacts{HeadSHA: "head"},
	}
	var out []string
	for _, s := range prScript {
		now = now.Add(time.Hour)
		if s.label != "" {
			it.labels = append(it.labels, s.label)
		}
		if s.set != nil {
			s.set(&f)
		}
		f.Labels = slices.Clone(it.labels)
		lane := stageengine.SimulatedLane(f)
		if s.lane != "" {
			lane.Reason = s.lane
		}
		f.PR.Lanes = []stageengine.LaneFact{lane}
		state := stageengine.DeriveFromModel(p, stagelabels.PRItem).Derive(f).ModelState
		tr, err := engine.Reconcile(context.Background(), f)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		line := fmt.Sprintf("%-26s %s: %s", s.name, tr.To, tr.Reason)
		if state != "" {
			line += " | state " + state
		}
		if target, ok := p.DispatchFor(state); ok {
			line += " | handed to " + target.Profile
			if target.Reply != "" {
				line += " on " + target.Reply
			}
		}
		slices.Sort(it.labels)
		out = append(out, line+" | labels "+strings.Join(it.labels, ", "))
	}
	return out
}
