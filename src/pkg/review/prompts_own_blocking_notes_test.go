package review

import (
	"os/exec"
	"strings"
	"testing"
)

// hivecommons/hive#21694: with review.own_threads.resolve_fixed_blocking on,
// an approval of a new head resolves the hive's outdated blocking note, but
// priorNotesInstruction tells the reviewer not to re-report a note raised
// at an earlier head. Every kick on every dispatch path must then ask the
// reviewer to fetch those notes, re-check each one, and not approve while
// one still stands; with the setting off the kick says nothing about them.
func TestDispatchedKicksRecheckOwnBlockingNotesOnlyWhenOn(t *testing.T) {
	prs := []PullRequest{{Repo: "acme/widget", Number: 41, HeadSHA: "sha1", Author: "hive-bot[bot]"}}
	base := DispatchOptions{
		RequireApproval: true, FanOut: true, MaxParallelReviews: 5,
		Agents:   []AgentCapability{reviewer("r1"), reviewer("r2")},
		AIAuthor: "hive",
	}
	for _, combined := range []bool{true, false} {
		for _, on := range []bool{true, false} {
			o := base
			o.CombinedPerspectives = combined
			o.VerifyOwnBlockingNotes = on
			plan := PlanDispatch(prs, Artifact{}, DispatchState{}, o)
			if len(plan.ReviewKicks) == 0 {
				t.Fatalf("combined=%v on=%v: no kicks", combined, on)
			}
			for _, k := range plan.ReviewKicks {
				has := strings.Contains(k.Message, "THE HIVE'S OPEN BLOCKING NOTES")
				if has != on {
					t.Fatalf("combined=%v on=%v perspective=%s: section present=%v", combined, on, k.Perspective, has)
				}
				if !on {
					if strings.Contains(k.Message, "hive-finding-severity") {
						t.Errorf("combined=%v: setting off, but the kick fetches the hive's notes", combined)
					}
					continue
				}
				for _, want := range []string{
					"gh api graphql --paginate -f owner=acme -f name=widget -F number=41",
					"select(.isResolved | not)",
					"(medium|high|critical)",
					"An outdated thread (isOutdated) only means the lines moved",
					"it is an in-scope finding again",
					"do not approve",
					"This overrides the rule above against re-reporting a note raised at an earlier head",
					"Do not reply in, react to, or resolve these threads",
					"If the fetch fails, say so in your summary and do not approve",
				} {
					if !strings.Contains(k.Message, want) {
						t.Errorf("combined=%v perspective=%s: kick missing %q", combined, k.Perspective, want)
					}
				}
			}
		}
	}
}

// Review heads (agents.<name>.review_heads) build their own kicks; they
// carry the section too.
func TestOwnBlockingNotesSectionInBothPromptBuilders(t *testing.T) {
	pr := PullRequest{Repo: "acme/widget", Number: 41, HeadSHA: "sha1"}
	for name, got := range map[string]string{
		"single":   BuildPerspectivePromptWith(PerspectiveSecurity, pr, PromptOptions{VerifyOwnBlockingNotes: true, HeadRecordOnly: "h1"}),
		"combined": BuildCombinedPrompt(pr, DefaultPerspectives, PromptOptions{VerifyOwnBlockingNotes: true, HeadRecordOnly: "h1"}),
	} {
		if !strings.Contains(got, "THE HIVE'S OPEN BLOCKING NOTES") {
			t.Errorf("%s: no blocking-notes section with the setting on", name)
		}
	}
}

// The decision step's verdict is the one the merge lanes act on, so its kick
// must re-check the notes too and must not drop one as a restatement.
func TestDecisionKickRechecksOwnBlockingNotesOnlyWhenOn(t *testing.T) {
	for _, on := range []bool{true, false} {
		opts := headsOpts()
		opts.VerifyOwnBlockingNotes = on
		plan := PlanDispatch([]PullRequest{dispatchPR("sha1")}, Artifact{Items: []Aggregate{awaitingAgg()}}, DispatchState{}, opts)
		if len(plan.ReviewKicks) != 1 || !plan.ReviewKicks[0].Decision {
			t.Fatalf("on=%v: kicks = %+v, want the decision kick", on, plan.ReviewKicks)
		}
		msg := plan.ReviewKicks[0].Message
		for _, want := range []string{
			"THE HIVE'S OPEN BLOCKING NOTES",
			"gh api graphql --paginate -f owner=acme -f name=hive -F number=7",
			"You MUST list it in findings",
			"overrides every rule below about restated or earlier-head findings",
			"If the fetch fails, say so in your summary and do not approve any perspective",
		} {
			if strings.Contains(msg, want) != on {
				t.Errorf("on=%v: %q present=%v", on, want, !on)
			}
		}
	}
}

// The jq filter is the whole selection: run it on a GraphQL page with an
// open medium note (outdated), an open high note with a spaced marker, an
// open low note, a resolved critical note, an unmarked note and a security
// note. Only the medium and high ones are selected.
func TestOwnBlockingNotesFilterSelectsOpenBlockingNotes(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not installed")
	}
	section := buildOwnBlockingNotesInstruction(PullRequest{Repo: "o/r", Number: 1}, true)
	_, after, ok := strings.Cut(section, "--jq '")
	if !ok {
		t.Fatalf("no --jq filter in section:\n%s", section)
	}
	filter, _, ok := strings.Cut(after, "'\n")
	if !ok {
		t.Fatalf("unterminated --jq filter:\n%s", section)
	}
	page := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[
{"isResolved":false,"isOutdated":true,"path":"m.go","line":1,"comments":{"nodes":[{"author":{"login":"hive"},"body":"x may be nil\n<!-- hive-finding-severity:medium -->","url":"u1"}]}},
{"isResolved":false,"isOutdated":false,"path":"h.go","line":2,"comments":{"nodes":[{"author":{"login":"hive"},"body":"race\n<!-- hive-finding-severity: HIGH -->","url":"u2"}]}},
{"isResolved":false,"isOutdated":true,"path":"l.go","line":3,"comments":{"nodes":[{"author":{"login":"hive"},"body":"nit\n<!-- hive-finding-severity:low -->","url":"u3"}]}},
{"isResolved":true,"isOutdated":true,"path":"c.go","line":4,"comments":{"nodes":[{"author":{"login":"hive"},"body":"bad\n<!-- hive-finding-severity:critical -->","url":"u4"}]}},
{"isResolved":false,"isOutdated":true,"path":"n.go","line":5,"comments":{"nodes":[{"author":{"login":"hive"},"body":"no marker","url":"u5"}]}},
{"isResolved":false,"isOutdated":true,"path":"s.go","line":6,"comments":{"nodes":[{"author":{"login":"hive"},"body":"leak\n<!-- hive-finding-severity:security -->","url":"u6"}]}}
]}}}}}`
	cmd := exec.Command(jq, "-c", filter)
	cmd.Stdin = strings.NewReader(page)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq failed: %v\n%s", err, out)
	}
	got := string(out)
	for _, want := range []string{`"path":"m.go"`, `"path":"h.go"`} {
		if !strings.Contains(got, want) {
			t.Errorf("filter dropped open blocking note %s:\n%s", want, got)
		}
	}
	for _, bad := range []string{`"path":"l.go"`, `"path":"c.go"`, `"path":"n.go"`, `"path":"s.go"`} {
		if strings.Contains(got, bad) {
			t.Errorf("filter selected %s:\n%s", bad, got)
		}
	}
}
