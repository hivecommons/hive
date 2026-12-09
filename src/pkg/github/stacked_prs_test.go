package github

import (
	"reflect"
	"testing"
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
		{Number: 10, Body: "Carries: #1, #2, #3, #99"}, // #99 is not open
		{Number: 11, Body: "Stack: #2, #11"},           // self-reference dropped
		{Number: 1},
		{Number: 2},
		{Number: 3},
		{Number: 20, Body: "Carries: #21"},
		{Number: 21, Body: "Carries: #20"}, // mutual: neither is carried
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

func TestCarriedPRsStore(t *testing.T) {
	var c carriedPRs
	if _, ok := c.stackOf("acme/app", 1); ok {
		t.Fatal("zero value reported a carried PR")
	}
	c.store("Acme/App", map[int]int{1: 10})
	if stack, ok := c.stackOf("acme/app", 1); !ok || stack != 10 {
		t.Fatalf("stackOf = %d, %v; want 10, true", stack, ok)
	}
	c.store("acme/app", nil)
	if _, ok := c.stackOf("acme/app", 1); ok {
		t.Fatal("an empty index must clear the repo's carried PRs")
	}
	var nilC *carriedPRs
	nilC.store("acme/app", map[int]int{1: 2})
	if _, ok := nilC.stackOf("acme/app", 1); ok {
		t.Fatal("nil receiver reported a carried PR")
	}
}

func TestRepoPRBreakdownTotalCountsCarried(t *testing.T) {
	b := RepoPRBreakdown{Actionable: 1, Hold: 1, Draft: 1, Filtered: 1, Carried: 2, Other: 1}
	if got := b.Total(); got != 7 {
		t.Fatalf("Total = %d, want 7", got)
	}
}
