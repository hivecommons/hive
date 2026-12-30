package automerge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// While a train is open the relay merges only what the lanes would merge
// beside it (hivecommons/hive#28780: a relayed merge that shared a file with
// the train closed it).
func TestRelayTrainHoldFollowsTheLanesRule(t *testing.T) {
	for name, tc := range map[string]struct {
		number  int
		base    string
		own     string
		off     bool
		held    bool
		outside bool
	}{
		"shares a file with a member": {number: 99, base: "main", own: "b.go", held: true, outside: true},
		"changes a workflow":          {number: 99, base: "main", own: ".github/workflows/ci.yml", held: true, outside: true},
		"shares no file":              {number: 99, base: "main", own: "other.go"},
		"is on another base":          {number: 99, base: "docs", own: "b.go"},
		"trains are switched off":     {number: 99, base: "main", own: "b.go", off: true},
		"is a member":                 {number: 10, base: "main", own: "a.go", held: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _, _, train := trainPRReconcileFixture(t, trainPRPending, 10, 11)
			trainPRLandServe(t, c, true, map[string][]string{"10": {"a.go"}, "11": {"b.go"}, "99": {tc.own}})
			if tc.off {
				c.trainPullRequestPolicy = nil
			}
			pr := trainPRMemberPR(tc.number, trainPRSHA(tc.number))
			pr.Base = &gh.PullRequestBranch{Ref: gh.Ptr(tc.base)}
			var hold *hgithub.TrainHoldError
			if got := errors.As(c.relayTrainHold(t.Context(), "acme", "widget", pr), &hold); got != tc.held {
				t.Fatalf("held = %v, want %v", got, tc.held)
			}
			if tc.held && (hold.Train != train || hold.Number != tc.number || hold.Outside != tc.outside) {
				t.Fatalf("hold = %+v, want #%d held by train #%d, outside = %v", hold, tc.number, train, tc.outside)
			}
		})
	}
}

// The relay's gate asks the question last: a pull request the lane refuses is
// still refused, and one it admits waits for the train.
func TestRelayMergeRefusalWaitsForAnOpenTrain(t *testing.T) {
	fx := validContributorFixture()
	fx.author, fx.baseRef = testHiveAppBotLogin, "main"
	engine, _ := relayGateEngine(t, &fx, defaultContributorLanePolicy(), Options{})
	if refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7"); err != nil || refusal != "" {
		t.Fatalf("no train open: refusal = %q err = %v, want the merge to go on", refusal, err)
	}
	engine.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}, ProofTTL: time.Hour}
	}
	engine.trainPRSetSession(trainPRSessionKey("acme", "widget", "main"), &trainPRSession{Number: 300, Base: "main", Members: []trainPRMemberRef{{PR: 10, Head: "h10"}}})
	refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
	var hold *hgithub.TrainHoldError
	if refusal != "" || !errors.As(err, &hold) || hold.Train != 300 || hold.Number != 7 {
		t.Fatalf("refusal = %q err = %v, want a wait for train #300", refusal, err)
	}
	if !strings.Contains(hold.Error(), "would void the open train") {
		t.Fatalf("words = %q, want them to say why it waits", hold.Error())
	}
}
