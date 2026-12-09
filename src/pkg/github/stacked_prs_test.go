package github

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
)

func TestParseCarries(t *testing.T) {
	const repo = "acme/app"
	cases := []struct {
		name string
		body string
		want []int
	}{
		{"none", "Fixes #12", nil},
		{"carries line", "Stack PR\n\nCarries: #3, #1, #2\n", []int{1, 2, 3}},
		{"stack line in a list", "- Stack: #7 #7 #5", []int{5, 7}},
		{"case and quote", "> CARRIES: #4", []int{4}},
		{"same repo qualified and url", "Carries: acme/app#8, https://github.com/acme/app/pull/9", []int{8, 9}},
		{"other repo ignored", "Carries: other/app#8, https://github.com/other/app/pull/9, #10", []int{10}},
		{"keyword mid-line ignored", "Tech stack: #3\nThis carries: #4", nil},
		{"several lines", "Carries: #1\nStack: #2", []int{1, 2}},
		{"and, semicolons and a full stop", "Carries: #1 and #2; #3.", []int{1, 2, 3}},
		{"crlf line ending", "Carries: #6\r\nmore", []int{6}},
		{"prose after stack is not a list", "Stack: Go + React (see #123)", nil},
		{"prose after carries is not a list", "Carries: the fix from #5 too", nil},
		{"prose line beside a list line", "Stack: Go (#123)\nCarries: #4", []int{4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseCarries(tc.body, repo); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseCarries(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

func TestCarriedIndex(t *testing.T) {
	prs := []stackBody{
		{Number: 10, Trusted: true, Body: "Carries: #1, #2, #3, #99"}, // #99 is not open
		{Number: 11, Trusted: true, Body: "Stack: #2, #11"},           // self-reference dropped
		{Number: 1},
		{Number: 2},
		{Number: 3},
		{Number: 20, Trusted: true, Body: "Carries: #21"},
		{Number: 21, Trusted: true, Body: "Carries: #20"}, // mutual: neither is carried
	}
	got := carriedIndex(prs, "acme/app")
	want := map[int]int{1: 10, 2: 10, 3: 10}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("carriedIndex = %v, want %v", got, want)
	}
	if idx := carriedIndex([]stackBody{{Number: 1, Body: "no stack"}}, "acme/app"); idx != nil {
		t.Fatalf("carriedIndex without stacks = %v, want nil", idx)
	}
}

// An untrusted stack carries only its own author's PRs: anyone may stack
// their own work, nobody may sideline someone else's by naming it.
func TestCarriedIndexUntrustedStackCarriesOnlyOwnPRs(t *testing.T) {
	prs := []stackBody{
		{Number: 30, Author: "Mallory", Body: "Carries: #1, #2"},
		{Number: 1, Author: "maintainer"},
		{Number: 2, Author: "mallory"},
	}
	got := carriedIndex(prs, "acme/app")
	if want := map[int]int{2: 30}; !reflect.DeepEqual(got, want) {
		t.Fatalf("carriedIndex = %v, want %v", got, want)
	}
}

func stackTestPR(number int, login, association, body string, draft, fork bool) *gh.PullRequest {
	headRepo := "acme/app"
	if fork {
		headRepo = login + "/app"
	}
	return &gh.PullRequest{
		Number:            gh.Ptr(number),
		Body:              gh.Ptr(body),
		Draft:             gh.Ptr(draft),
		AuthorAssociation: gh.Ptr(association),
		User:              &gh.User{Login: gh.Ptr(login), Type: gh.Ptr("User")},
		Head:              &gh.PullRequestBranch{Ref: gh.Ptr("stack"), Repo: &gh.Repository{FullName: gh.Ptr(headRepo)}},
		Base:              &gh.PullRequestBranch{Ref: gh.Ptr("main"), Repo: &gh.Repository{FullName: gh.Ptr("acme/app")}},
	}
}

// The stack PR's author must be trusted, its head must be in the repository
// itself and it must not be a draft before its Carries: line sidelines
// another author's PR.
func TestCarriedIndexFromPRsGatesOnStackTrust(t *testing.T) {
	constituent := stackTestPR(1, "maintainer", config.AuthorAssociationMember, "", false, false)
	cases := []struct {
		name  string
		stack *gh.PullRequest
		want  map[int]int
	}{
		{"trusted member", stackTestPR(40, "lead", config.AuthorAssociationMember, "Carries: #1", false, false), map[int]int{1: 40}},
		{"untrusted contributor", stackTestPR(40, "drive-by", config.AuthorAssociationContributor, "Carries: #1", false, false), nil},
		{"draft stack", stackTestPR(40, "lead", config.AuthorAssociationMember, "Carries: #1", true, false), nil},
		{"fork head", stackTestPR(40, "lead", config.AuthorAssociationMember, "Carries: #1", false, true), nil},
		{"bot by association only", func() *gh.PullRequest {
			pr := stackTestPR(40, "other-app[bot]", config.AuthorAssociationMember, "Carries: #1", false, false)
			pr.User.Type = gh.Ptr("Bot")
			return pr
		}(), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (&Client{}).carriedIndexFromPRs([]*gh.PullRequest{tc.stack, constituent, nil}, "acme/app")
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("carriedIndexFromPRs = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRepoPRBreakdownTotalCountsCarried(t *testing.T) {
	b := RepoPRBreakdown{Actionable: 1, Hold: 1, Draft: 1, Filtered: 1, Carried: 2, Other: 1}
	if got := b.Total(); got != 7 {
		t.Fatalf("Total = %d, want 7", got)
	}
}

func stackWirePR(number int, login, association, body string, labels ...string) wirePR {
	pr := wirePR{
		Number:            number,
		Title:             "change",
		User:              wireUser{Login: login},
		AuthorAssociation: association,
		Body:              body,
		CreatedAt:         hoursAgo(2),
		HTMLURL:           "https://github.com/acme/widget/pull/" + itoaTest(number),
		Head:              &wireBranch{Ref: "b" + itoaTest(number), SHA: "sha" + itoaTest(number), Repo: &wireRepo{FullName: "acme/widget"}},
		Base:              &wireBranch{Ref: "main", SHA: "base", Repo: &wireRepo{FullName: "acme/widget"}},
	}
	for _, l := range labels {
		pr.Labels = append(pr.Labels, wireLabel{Name: l})
	}
	return pr
}

func itoaTest(n int) string {
	return carriedReason(n)[len("Carried in #"):]
}

// fetchPRsWithDetails routes each constituent of a trusted stack out of the
// actionable and held-repair lists: plain into the carried bucket, held into
// Hold.Items plus a carried row, while draft and exempt keep their own
// buckets. An untrusted author's stack moves nothing it does not own.
func TestFetchPRs_RoutesCarriedPRs(t *testing.T) {
	const member = config.AuthorAssociationMember
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/pulls", prsHandler(t, []wirePR{
		stackWirePR(100, "lead", member, "Stack PR\n\nCarries: #1, #2, #3, #4"),
		stackWirePR(1, "dev", member, ""),
		stackWirePR(2, "dev", member, "", "hold"),
		func() wirePR { pr := stackWirePR(3, "dev", member, ""); pr.Draft = true; return pr }(),
		stackWirePR(4, "dev", member, "", "do-not-merge"),
		stackWirePR(200, "drive-by", config.AuthorAssociationContributor, "Carries: #5, #6"),
		stackWirePR(5, "dev", member, ""),
		stackWirePR(6, "drive-by", config.AuthorAssociationContributor, ""),
	}))
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widget"})

	actionable, held, heldPRs, _, _, total, breakdown, sidelined, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatalf("fetchPRsWithDetails: %v", err)
	}
	if total != 8 {
		t.Fatalf("total = %d, want 8", total)
	}
	var got []int
	for _, pr := range actionable {
		got = append(got, pr.Number)
	}
	if want := []int{5, 100, 200}; !sameInts(got, want) {
		t.Fatalf("actionable = %v, want %v (carried #1 out, untrusted stack moves only its author's #6)", got, want)
	}
	if len(held) != 1 || held[0].Number != 2 {
		t.Fatalf("Hold.Items = %+v, want held constituent #2", held)
	}
	if len(heldPRs) != 0 {
		t.Fatalf("PRs.Held = %+v, want none: a carried held PR is not repaired on its own", heldPRs)
	}
	rows := map[int]RepoWorkPR{}
	for _, row := range sidelined {
		rows[row.Number] = row
	}
	for n, want := range map[int][2]string{
		1: {workBucketPRCarried, "Carried in #100"},
		2: {workBucketPRCarried, "Held; Carried in #100"},
		3: {workBucketPRDraft, ""},
		4: {workBucketPRFiltered, ""},
		6: {workBucketPRCarried, "Carried in #200"},
	} {
		row, ok := rows[n]
		if !ok || row.Bucket != want[0] || (want[1] != "" && row.Reason != want[1]) {
			t.Errorf("sidelined row #%d = %+v (listed %v), want bucket %q reason %q", n, row, ok, want[0], want[1])
		}
	}
	if breakdown.Carried != 2 || breakdown.Hold != 1 || breakdown.Actionable != 3 || breakdown.Total() != total {
		t.Fatalf("breakdown = %+v, want carried 2, hold 1, actionable 3, total %d", breakdown, total)
	}
}

func sameInts(a, b []int) bool {
	m := map[int]int{}
	for _, n := range a {
		m[n]++
	}
	for _, n := range b {
		m[n]--
	}
	for _, v := range m {
		if v != 0 {
			return false
		}
	}
	return len(a) == len(b)
}

// A webhook re-read of a constituent cannot see the stack PR's body, so it
// keeps the placement the enumeration recorded in the snapshot, also after a
// restart when nothing else remembers the stacks. A re-read that sidelines
// it for its own reason (draft) still wins.
func TestApplyWebhookItem_KeepsCarriedPlacement(t *testing.T) {
	_, c := newHoldSourceTest(t)
	listedAt := time.Now().Add(-time.Hour)
	carriedRow := RepoWorkPR{Repo: "acme/widget", Number: 7, Title: "old", Bucket: workBucketPRCarried, Reason: "Carried in #9", UpdatedAt: listedAt}
	newResult := func() *ActionableResult {
		return &ActionableResult{
			GeneratedAt:       listedAt,
			WorkDetailsByRepo: map[string]RepoWorkDetails{"acme/widget": {PRs: []RepoWorkPR{carriedRow}}},
			TotalByRepo:       map[string]RepoCounts{"acme/widget": {PRs: 1}},
		}
	}
	reread := func(labels ...string) WebhookItemSnapshot {
		return heldWebhookSnapshot(c, heldWebhookPR(7, listedAt.Add(time.Minute), labels...), time.Now())
	}

	t.Run("push to a carried PR", func(t *testing.T) {
		r := newResult()
		if !r.ApplyWebhookItem(reread()) {
			t.Fatal("expected the re-read to patch the row")
		}
		if len(r.PRs.Items) != 0 || len(r.PRs.Held) != 0 {
			t.Fatalf("carried PR entered Items %+v / Held %+v", r.PRs.Items, r.PRs.Held)
		}
		rows := r.WorkDetailsByRepo["acme/widget"].PRs
		if len(rows) != 1 || rows[0].Bucket != workBucketPRCarried || rows[0].Reason != "Carried in #9" || rows[0].Title != "feat: a change" || rows[0].HeadSHA != "abc123" {
			t.Fatalf("work rows = %+v, want one refreshed carried row", rows)
		}
	})
	t.Run("hold label added", func(t *testing.T) {
		r := newResult()
		r.ApplyWebhookItem(reread("hold"))
		if len(r.PRs.Held) != 0 || len(r.Hold.Items) != 1 {
			t.Fatalf("held carried PR: PRs.Held %+v, Hold.Items %+v; want only the hold item", r.PRs.Held, r.Hold.Items)
		}
		rows := r.WorkDetailsByRepo["acme/widget"].PRs
		if len(rows) != 1 || rows[0].Reason != "Held; Carried in #9" {
			t.Fatalf("work rows = %+v, want Held; Carried in #9", rows)
		}
	})
	t.Run("marked draft", func(t *testing.T) {
		r := newResult()
		pr := heldWebhookPR(7, listedAt.Add(time.Minute))
		pr.Draft = gh.Ptr(true)
		snap := heldWebhookSnapshot(c, pr, time.Now())
		snap.Draft = true
		r.ApplyWebhookItem(snap)
		rows := r.WorkDetailsByRepo["acme/widget"].PRs
		if len(rows) != 1 || rows[0].Bucket != workBucketPRDraft {
			t.Fatalf("work rows = %+v, want the draft row", rows)
		}
	})
	t.Run("not carried before", func(t *testing.T) {
		r := &ActionableResult{GeneratedAt: listedAt, TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 0}}}
		r.ApplyWebhookItem(reread())
		if len(r.PRs.Items) != 1 {
			t.Fatalf("Items = %+v, want the PR actionable", r.PRs.Items)
		}
	})
}
