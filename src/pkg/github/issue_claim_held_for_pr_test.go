package github

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// IssueClaimHeldForPR lets the merge gates pass a pull request's own claim.
// It must answer true for that claim only: every other shape keeps the gate.
func TestIssueClaimHeldForPR(t *testing.T) {
	now := time.Now()
	own := issueclaim.Claim{
		Identity: "dave", Kind: string(claims.KindContributor),
		PRRepo: "o/r", PRNumber: 7,
		StartedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
	}
	with := func(f func(*issueclaim.Claim)) issueclaim.Claim {
		c := own
		f(&c)
		return c
	}
	// The hive's App applied the label: that is the ledger speaking.
	byHive := sessionClaimForge{
		labels:   []string{claimedByHumanLabel},
		timeline: []string{claimLabelEvent("labeled", sessionAppBot, sessionLabeledAt)},
	}
	unreadable := byHive
	unreadable.timelineStatus = http.StatusInternalServerError

	for _, tc := range []struct {
		name    string
		ledger  map[string]issueclaim.Claim
		forge   sessionClaimForge
		setup   func(*Client)
		want    bool
		wantErr bool
	}{
		{name: "the pull request's own claim", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: byHive, want: true},
		{name: "own claim under the short repo spelling", ledger: map[string]issueclaim.Claim{"r": own}, forge: byHive, want: true},
		{name: "no claim", forge: byHive},
		{name: "expired claim", ledger: map[string]issueclaim.Claim{"o/r": with(func(c *issueclaim.Claim) { c.ExpiresAt = now.Add(-time.Minute) })}, forge: byHive},
		{name: "not a relay's claim", ledger: map[string]issueclaim.Claim{"o/r": with(func(c *issueclaim.Claim) { c.Kind = string(claims.KindAgent) })}, forge: byHive},
		{name: "no pull request recorded", ledger: map[string]issueclaim.Claim{"o/r": with(func(c *issueclaim.Claim) { c.PRRepo, c.PRNumber = "", 0 })}, forge: byHive},
		{name: "another pull request", ledger: map[string]issueclaim.Claim{"o/r": with(func(c *issueclaim.Claim) { c.PRNumber = 8 })}, forge: byHive},
		{name: "same number in another repository", ledger: map[string]issueclaim.Claim{"o/r": with(func(c *issueclaim.Claim) { c.PRRepo = "o/other" })}, forge: byHive},
		{
			name:   "a second claim under the other spelling",
			ledger: map[string]issueclaim.Claim{"o/r": own, "r": with(func(c *issueclaim.Claim) { c.PRNumber = 8 })},
			forge:  byHive,
		},
		{name: "a person claimed the issue too", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: ownerClaimedByHand()},
		{name: "the person's claim cannot be read", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: unreadable, wantErr: true},
		{
			name: "no App identity", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: byHive,
			setup: func(c *Client) { c.SetAppBotLogin("") },
		},
		{
			name: "claims off", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: byHive,
			setup: func(c *Client) { c.SetIssueClaims(func() (bool, time.Duration) { return false, 0 }) },
		},
		{
			name: "ledger not built yet", ledger: map[string]issueclaim.Claim{"o/r": own}, forge: byHive,
			setup: func(c *Client) { c.SetIssueClaimLedgerReady(func() bool { return false }) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := sessionClient(t, tc.forge)
			c.SetIssueClaims(func() (bool, time.Duration) { return true, time.Hour })
			c.SetIssueClaimLedger(func(repo string, _ int) (issueclaim.Claim, bool) {
				claim, ok := tc.ledger[repo]
				return claim, ok
			})
			if tc.setup != nil {
				tc.setup(c)
			}
			got, err := c.IssueClaimHeldForPR(context.Background(), "o/r", 42, "o/r", 7, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("IssueClaimHeldForPR = %v, want %v", got, tc.want)
			}
		})
	}
}
