package automerge

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// stackedTestTransport is a real client whose stacked-PR answers are fixed.
type stackedTestTransport struct {
	*hgithub.Client
	carried map[int]int
	native  map[int]hgithub.NativeStackEntry
}

func (s stackedTestTransport) CarriedIn(repo string, number int, head string) (hgithub.CarriedPR, bool) {
	if repo != "acme/widget" {
		return hgithub.CarriedPR{}, false
	}
	stack, ok := s.carried[number]
	return hgithub.CarriedPR{Stack: stack, Signal: hgithub.StackSignalHead, HeadSHA: head}, ok
}

func (s stackedTestTransport) NativeStackEntry(repo string, number int) (hgithub.NativeStackEntry, bool) {
	e, ok := s.native[number]
	return e, ok && repo == "acme/widget"
}

func newStackedPrefilterEngine(t *testing.T) *Engine {
	t.Helper()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	client.SetAppBotLogin(testHiveAppBotLogin)
	tr := stackedTestTransport{
		Client:  client,
		carried: map[int]int{1601: 1660},
		native: map[int]hgithub.NativeStackEntry{
			201: {Stack: 4, Position: 1, Size: 3, OpenPosition: 1, OpenSize: 3},
			202: {Stack: 4, Position: 2, Size: 3, OpenPosition: 2, OpenSize: 3},
			// The last open layer of a stack whose lower layers merged:
			// GitHub's position 9, but next to merge.
			1521: {Stack: 1580, Position: 9, Size: 9, OpenPosition: 1, OpenSize: 1},
		},
	}
	return New(tr, Options{
		TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
			return TrustedAuthorDecision{Allowed: strings.EqualFold(login, "alice"), Role: requireRole}
		},
	})
}

// hivecommons/hive#22615: no merge lane merges a carried PR on its own, nor
// a native-stack layer above the bottom; the bottom layer and ordinary PRs
// are unaffected.
func TestStackedPRsRefusedByEveryMergeLane(t *testing.T) {
	c := newStackedPrefilterEngine(t)
	pr := func(n int, login string) *gh.PullRequest {
		return selfAuthoredListPR(func(p *gh.PullRequest) {
			p.Number = gh.Ptr(n)
			p.User = &gh.User{Login: gh.Ptr(login)}
			p.AuthorAssociation = gh.Ptr("CONTRIBUTOR")
		})
	}
	cases := []struct {
		n    int
		want string
	}{
		{1601, "carried-in-#1660"},
		{202, "native-stack-layer-2-of-3"},
	}
	for _, tc := range cases {
		if got := c.prefilterSelfAuthoredPRIn("acme", "widget", pr(tc.n, testHiveAppBotLogin)); got != tc.want {
			t.Errorf("self-authored #%d: prefilter = %q, want %q", tc.n, got, tc.want)
		}
		if got := c.prefilterTrustedAuthorPR("acme", "widget", pr(tc.n, "alice"), TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}); got != tc.want {
			t.Errorf("trusted author #%d: prefilter = %q, want %q", tc.n, got, tc.want)
		}
		// The contributor lane's refusal also stops the fix-pr nudge to a
		// relay: no fix-pr for a carried constituent.
		if got := c.prefilterContributorLanePRIn(context.Background(), "acme", "widget", pr(tc.n, "mallory"), defaultContributorLanePolicy()); got != tc.want {
			t.Errorf("contributor #%d: prefilter = %q, want %q", tc.n, got, tc.want)
		}
	}
	for _, n := range []int{201, 1521, 7} {
		if got := c.prefilterSelfAuthoredPRIn("acme", "widget", pr(n, testHiveAppBotLogin)); strings.HasPrefix(got, "carried") || strings.HasPrefix(got, "native-stack") {
			t.Errorf("#%d refused as %q; the bottom layer and standalone PRs merge as before", n, got)
		}
	}
	// A transport without the hook sees no stacks.
	plain := newPrefilterEngine(t)
	if got := plain.stackedSkipReason("acme", "widget", pr(1601, testHiveAppBotLogin)); got != "" {
		t.Errorf("plain client skip = %q, want none", got)
	}
}

// hivecommons/hive#22847: a layer the hive re-targeted after the layer below
// closed unmerged carries hgithub.StackRetargetedLabel until CI is green at
// the new base; every merge lane refuses it meanwhile, even on a transport
// that knows no stacks, and merges it as before once the label is gone.
func TestStackRetargetedLayerRefusedByEveryMergeLane(t *testing.T) {
	pr := func(login string, labels ...string) *gh.PullRequest {
		return selfAuthoredListPR(func(p *gh.PullRequest) {
			p.Number = gh.Ptr(11)
			p.User = &gh.User{Login: gh.Ptr(login)}
			p.AuthorAssociation = gh.Ptr("CONTRIBUTOR")
			p.Labels = nil
			for _, l := range labels {
				p.Labels = append(p.Labels, &gh.Label{Name: gh.Ptr(l)})
			}
		})
	}
	c := newStackedPrefilterEngine(t)
	const want = "stack-retargeted"
	if got := c.prefilterSelfAuthoredPRIn("acme", "widget", pr(testHiveAppBotLogin, hgithub.StackRetargetedLabel)); got != want {
		t.Errorf("self-authored: prefilter = %q, want %q", got, want)
	}
	if got := c.prefilterTrustedAuthorPR("acme", "widget", pr("alice", hgithub.StackRetargetedLabel), TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}); got != want {
		t.Errorf("trusted author: prefilter = %q, want %q", got, want)
	}
	if got := c.prefilterContributorLanePRIn(context.Background(), "acme", "widget", pr("mallory", hgithub.StackRetargetedLabel), defaultContributorLanePolicy()); got != want {
		t.Errorf("contributor: prefilter = %q, want %q", got, want)
	}
	if got := newPrefilterEngine(t).stackedSkipReason("acme", "widget", pr(testHiveAppBotLogin, hgithub.StackRetargetedLabel)); got != want {
		t.Errorf("plain transport: skip = %q, want %q", got, want)
	}
	if got := c.stackedSkipReason("acme", "widget", pr(testHiveAppBotLogin)); got != "" {
		t.Errorf("released layer: skip = %q, want none", got)
	}
}
