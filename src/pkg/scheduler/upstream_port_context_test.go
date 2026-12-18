package scheduler

import (
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

// The "port this" handoff (hivecommons/hive#9969): an upstream-watch issue
// kicked to a fixer carries the upstream patch URL in its kick context, so the
// fixer starts from the diff instead of hunting for it.

func newUpstreamPortScheduler(t *testing.T, repos map[string]config.UpstreamWatchRepo) *Scheduler {
	t.Helper()
	cfg := &config.Config{
		Project:       config.ProjectConfig{Org: "myorg", Repos: []string{"myorg/fork"}},
		UpstreamWatch: config.UpstreamWatchConfig{Enabled: true, Repos: repos},
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

func upstreamPortIssue(labels []string, body string) github.Issue {
	return github.Issue{
		Repo: "myorg/fork", Number: 7, Title: "upstream: fix the thing",
		Labels: labels, Body: body, URL: "https://github.com/myorg/fork/issues/7",
	}
}

func upstreamPortBody(t *testing.T, ref string) string {
	t.Helper()
	return upstreamwatch.RenderIssue("up/stream", upstreamwatch.Item{
		Kind: upstreamwatch.KindPR, Ref: ref, Title: "fix: the thing", HTMLURL: "https://example.test/pr/42",
	}, upstreamwatch.Judgement{Class: upstreamwatch.ClassBugfix, Difficulty: upstreamwatch.DifficultyEasy, Applicable: true},
		"upstream/port").Body
}

func TestUpstreamPortDiffURLInKickList(t *testing.T) {
	s := newUpstreamPortScheduler(t, map[string]config.UpstreamWatchRepo{"myorg/fork": {}})
	issue := upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, upstreamPortBody(t, "upstream#42"))
	out, _ := s.formatIssueListWithPolicy([]github.Issue{issue})
	if !strings.Contains(out, "https://github.com/up/stream/pull/42.diff") {
		t.Errorf("kick list missing the upstream patch URL:\n%s", out)
	}
	if !strings.Contains(out, "upstream patch:") {
		t.Errorf("kick list missing the port-this handoff line:\n%s", out)
	}
}

// A repo may rename the label; the handoff follows the configured one.
func TestUpstreamPortDiffURLHonoursConfiguredLabel(t *testing.T) {
	s := newUpstreamPortScheduler(t, map[string]config.UpstreamWatchRepo{"myorg/fork": {Label: "port/me"}})
	body := upstreamPortBody(t, "upstream#42")
	withCustom := upstreamPortIssue([]string{"port/me"}, body)
	if out, _ := s.formatIssueListWithPolicy([]github.Issue{withCustom}); !strings.Contains(out, "/pull/42.diff") {
		t.Errorf("configured label not honoured:\n%s", out)
	}
	withDefault := upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, body)
	if out, _ := s.formatIssueListWithPolicy([]github.Issue{withDefault}); strings.Contains(out, "/pull/42.diff") {
		t.Errorf("default label matched although the repo renamed it:\n%s", out)
	}
}

func TestUpstreamPortDiffURLAbsentWhenNotApplicable(t *testing.T) {
	marker := upstreamPortBody(t, "upstream#42")
	for _, tc := range []struct {
		name   string
		repos  map[string]config.UpstreamWatchRepo
		issue  github.Issue
		reason string
	}{
		{
			name:  "watch not configured",
			repos: nil,
			issue: upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, marker),
		},
		{
			name:  "no upstream label",
			repos: map[string]config.UpstreamWatchRepo{"myorg/fork": {}},
			issue: upstreamPortIssue([]string{"bug"}, marker),
		},
		{
			name:  "no marker in body",
			repos: map[string]config.UpstreamWatchRepo{"myorg/fork": {}},
			issue: upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "an ordinary issue body"),
		},
		{
			name:  "release marker has no diff",
			repos: map[string]config.UpstreamWatchRepo{"myorg/fork": {}},
			issue: upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "<!-- upstream-ref: up/stream@v1.0 -->"),
		},
		{
			name:  "marker is not echoed as a link",
			repos: map[string]config.UpstreamWatchRepo{"myorg/fork": {}},
			issue: upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "<!-- upstream-ref: https://evil.test/x#1 -->"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newUpstreamPortScheduler(t, tc.repos)
			out, _ := s.formatIssueListWithPolicy([]github.Issue{tc.issue})
			if strings.Contains(out, "upstream patch:") {
				t.Errorf("unexpected port-this handoff line:\n%s", out)
			}
		})
	}
}

// Every upstream-port issue, including a release marker with no diff, tells
// the fixer how to mark an upstream-merge PR so hive lands it as a merge
// commit (#11508); other issues get no hint.
func TestUpstreamPortKickCarriesSyncHint(t *testing.T) {
	s := newUpstreamPortScheduler(t, map[string]config.UpstreamWatchRepo{"myorg/fork": {}})
	release := upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "<!-- upstream-ref: up/stream@v1.0 -->")
	out, _ := s.formatIssueListWithPolicy([]github.Issue{release})
	if !strings.Contains(out, "chore: sync upstream <range>") || !strings.Contains(out, github.UpstreamSyncLabel) {
		t.Errorf("kick list missing the upstream-sync hint:\n%s", out)
	}
	plain := upstreamPortIssue([]string{"bug"}, "an ordinary issue body")
	if out, _ := s.formatIssueListWithPolicy([]github.Issue{plain}); strings.Contains(out, "sync upstream") {
		t.Errorf("unexpected upstream-sync hint on a plain issue:\n%s", out)
	}
	unconfigured := newUpstreamPortScheduler(t, nil)
	if out, _ := unconfigured.formatIssueListWithPolicy([]github.Issue{release}); strings.Contains(out, "sync upstream") {
		t.Errorf("unexpected upstream-sync hint without upstream_watch:\n%s", out)
	}
}

// The upstream-port kick carries the upstream watch's own presence verdict
// (upstreamwatch.Present, recorded in the watch state for the filed issue),
// so the agent that closes a port issue uses the check the filing used
// instead of matching commit subjects (hivecommons/hive#20911). The upstream
// patch line stays, and a missing verdict reads as unknown.
func TestUpstreamPortKickCarriesPresenceVerdict(t *testing.T) {
	s := newUpstreamPortScheduler(t, map[string]config.UpstreamWatchRepo{"myorg/fork": {}})
	issue := upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, upstreamPortBody(t, "upstream#42"))
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	verdicts := map[int]upstreamwatch.PresenceVerdict{}
	var asked []string
	s.SetUpstreamPresenceLookup(func(repo string, number int, markerRef string) (upstreamwatch.PresenceVerdict, bool) {
		asked = append(asked, fmt.Sprintf("%s#%d %s", repo, number, markerRef))
		v, ok := verdicts[number]
		return v, ok
	})
	kick := func() string {
		out, _ := s.formatIssueListWithPolicy([]github.Issue{issue})
		if !strings.Contains(out, "https://github.com/up/stream/pull/42.diff") {
			t.Errorf("kick list lost the upstream patch URL:\n%s", out)
		}
		return out
	}

	verdicts[7] = upstreamwatch.PresenceVerdict{Present: true, ForkSHA: "f1b2c3d4e5f60718", How: "same patch, matched by subject", CheckedAt: at}
	out := kick()
	for _, want := range []string{"presence check (2026-09-01 12:00 UTC)", "already carries the upstream change as f1b2c3d4e5f60718 (same patch, matched by subject)"} {
		if !strings.Contains(out, want) {
			t.Errorf("present verdict missing %q:\n%s", want, out)
		}
	}
	if want := []string{"myorg/fork#7 up/stream#42"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("lookup asked %v, want %v", asked, want)
	}

	verdicts[7] = upstreamwatch.PresenceVerdict{CheckedAt: at}
	if out := kick(); !strings.Contains(out, "no commit on this fork's default branch carries the upstream change") ||
		!strings.Contains(out, "hand port with a different diff is not detected") {
		t.Errorf("not-present verdict missing:\n%s", out)
	}

	delete(verdicts, 7)
	if out := kick(); !strings.Contains(out, "presence check: unknown") {
		t.Errorf("missing verdict not reported as unknown:\n%s", out)
	}
	s.SetUpstreamPresenceLookup(nil)
	if out := kick(); !strings.Contains(out, "presence check: unknown") {
		t.Errorf("no lookup installed not reported as unknown:\n%s", out)
	}

	// Only an upstream-port issue with a well-formed marker gets the line.
	for name, other := range map[string]github.Issue{
		"plain issue":     upstreamPortIssue([]string{"bug"}, upstreamPortBody(t, "upstream#42")),
		"label no marker": upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "an ordinary issue body"),
		"forged marker":   upstreamPortIssue([]string{config.DefaultUpstreamWatchLabel}, "<!-- upstream-ref: https://evil.test/x#1 -->"),
	} {
		if out, _ := s.formatIssueListWithPolicy([]github.Issue{other}); strings.Contains(out, "presence check") {
			t.Errorf("%s: unexpected presence line:\n%s", name, out)
		}
	}
	if out, _ := newUpstreamPortScheduler(t, nil).formatIssueListWithPolicy([]github.Issue{issue}); strings.Contains(out, "presence check") {
		t.Errorf("unexpected presence line without upstream_watch:\n%s", out)
	}
}
