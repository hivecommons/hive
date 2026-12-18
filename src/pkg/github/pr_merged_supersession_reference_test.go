package github

import (
	"context"
	"testing"
)

// A PR that only references the closed issue keeps live work, so the merged
// PR that closed that issue did not supersede it. hivecommons/hive#24338 and
// #24339 (pin bumps whose body read `Part of #8419`, the tracker #8430
// implemented) were reported as "already fixed by merged PR #8430" and
// recommended for closure while both pins were still unmoved. The detector
// must mark such a link ReferenceOnly, and a PR that claims to close the
// issue must not carry the mark.
func TestDetectMergedSupersession_ReferenceOnlyNeedsAClosingClaim(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		referenceOnly bool
	}{
		{name: "Part of a closed tracker is a reference", body: "Part of #8419\n\nAutomated pin bump.", referenceOnly: true},
		{name: "Fixes is a closing claim", body: "Fixes #8419\n\nAutomated pin bump.", referenceOnly: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			org, repo := "hivecommons", "hive"
			server, _ := supersessionSweepServer(t, org, repo,
				[]supersessionPRFixture{
					{Number: 24338, Title: "images: bump muse", Body: tc.body, Author: "clubanderson", Files: []string{"src/Dockerfile"}},
					{Number: 8430, Title: "bump the pins automatically", Body: "Fixes #8419", Author: "clubanderson", Merged: true, SHA: "75f8075abcdef0123456789abcdef0123456789", Files: []string{"src/scripts/cli-pin-bump.sh"}},
				},
				[]supersessionIssueFixture{{Number: 8419, State: "closed", GraphQLCloserPR: 8430}},
			)
			defer server.Close()

			c := newTestClient(t, server, org, []string{repo})
			c.SetAppBotLogin("hive-app[bot]")
			pr, _, err := c.client.PullRequests.Get(context.Background(), org, repo, 24338)
			if err != nil {
				t.Fatalf("reading the open PR: %v", err)
			}
			got, ok, err := c.DetectMergedSupersession(context.Background(), repo, pr)
			if err != nil {
				t.Fatalf("DetectMergedSupersession: %v", err)
			}
			if !ok {
				t.Fatalf("detector found nothing; the link to #8419 is real")
			}
			if got.Closer != 8430 || got.Issue != 8419 {
				t.Fatalf("detector = %+v, want closer #8430 closing #8419", got)
			}
			if got.ReferenceOnly != tc.referenceOnly {
				t.Fatalf("ReferenceOnly = %v, want %v for body %q", got.ReferenceOnly, tc.referenceOnly, tc.body)
			}
		})
	}
}
