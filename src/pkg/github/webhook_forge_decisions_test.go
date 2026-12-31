package github

import (
	"reflect"
	"testing"
	"time"
)

// hivecommons/hive#28820: a person's close on the forge and a merged revert
// are read from deliveries the hive already receives, so the adjudicator's
// track record can count them. Nothing here calls GitHub.

func TestWebhookRevertTargets(t *testing.T) {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		pr    MergedPRText
		want  []int
		found bool
	}{
		{"body reference", MergedPRText{Repo: "org/repo", Number: 9, Title: "Revert \"x\"", Body: "Reverts org/repo#12", MergedAt: at}, []int{12}, true},
		{"generated title", MergedPRText{Repo: "org/repo", Number: 9, Title: "Revert \"Original title (#12)\"", Body: "", MergedAt: at}, []int{12}, true},
		{"sha only", MergedPRText{Repo: "org/repo", Number: 9, Title: "Revert \"x\"", Body: "This reverts commit abcdef1234", MergedAt: at}, nil, false},
		{"not a revert", MergedPRText{Repo: "org/repo", Number: 9, Title: "Fix the cache key", Body: "Reverts nothing", MergedAt: at}, nil, false},
		{"another repo named", MergedPRText{Repo: "org/repo", Number: 9, Title: "Revert \"x\"", Body: "Reverts other/repo#12", MergedAt: at}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := webhookRevertTargets(tt.pr)
			if !tt.found {
				if got != nil {
					t.Fatalf("revert = %+v, want none", got)
				}
				return
			}
			if got == nil || !reflect.DeepEqual(got.Targets, tt.want) || got.Number != tt.pr.Number || !got.At.Equal(at) || got.Repo != tt.pr.Repo {
				t.Fatalf("revert = %+v, want targets %v on #%d", got, tt.want, tt.pr.Number)
			}
		})
	}
}

func TestWebhookClosedByPerson(t *testing.T) {
	c, clock := setupWebhookCacheTest(t)
	closedAt := clock.now.Add(-time.Minute).UTC()
	prClosed := `{"action":"closed","sender":{"login":"sam"},"pull_request":{"number":5,"merged":false,"closed_at":"` + closedAt.Format(time.RFC3339) + `"},"repository":{"full_name":"org/repo"}}`
	issueClosed := `{"action":"closed","sender":{"login":"sam"},"issue":{"number":6,"closed_at":"` + closedAt.Format(time.RFC3339) + `"},"repository":{"full_name":"org/repo"}}`
	tests := []struct {
		name    string
		event   string
		payload string
		want    *WebhookClosed
	}{
		{"a person closes a pull request", "pull_request", prClosed, &WebhookClosed{Repo: "org/repo", Number: 5, IsPR: true, By: "sam", At: closedAt}},
		{"a person closes an issue", "issues", issueClosed, &WebhookClosed{Repo: "org/repo", Number: 6, By: "sam", At: closedAt}},
		{"a bot closes it", "pull_request", `{"action":"closed","sender":{"login":"renovate[bot]"},"pull_request":{"number":5,"merged":false},"repository":{"full_name":"org/repo"}}`, nil},
		{"the hive closes it", "issues", `{"action":"closed","sender":{"login":"org-hive[bot]"},"issue":{"number":6},"repository":{"full_name":"org/repo"}}`, nil},
		{"nobody named", "issues", `{"action":"closed","issue":{"number":6},"repository":{"full_name":"org/repo"}}`, nil},
		{"a merge is not a close", "pull_request", `{"action":"closed","sender":{"login":"sam"},"pull_request":{"number":5,"merged":true},"repository":{"full_name":"org/repo"}}`, nil},
		{"an issue number that is a pull request", "issues", `{"action":"closed","sender":{"login":"sam"},"issue":{"number":5,"pull_request":{"url":"x"}},"repository":{"full_name":"org/repo"}}`, nil},
		{"another action", "issues", `{"action":"reopened","sender":{"login":"sam"},"issue":{"number":6},"repository":{"full_name":"org/repo"}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c.SetHiveIdentity(HiveIdentity{AppLogin: "org-hive[bot]"})
			res, err := c.HandleWebhookEvent(tt.event, []byte(tt.payload))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.Closed, tt.want) {
				t.Fatalf("closed = %+v, want %+v", res.Closed, tt.want)
			}
		})
	}
}
