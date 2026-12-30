package config

import "testing"

// A repository held below the hive's level limits issue filing there
// (hivecommons/hive#28677); a repository without an override is untouched.
func TestIssueRepoPolicyRefusal(t *testing.T) {
	hive, low := 6, 3
	c := &Config{ACMMLevel: &hive}
	c.Project.Org = "o"
	c.Project.RepoPolicies = []RepoPolicy{{Repo: "o/held", ACMMLevel: &low}}

	if err := c.IssueRepoPolicyRefusal("scanner", "o/other", "issue"); err != nil {
		t.Fatalf("repo without override refused: %v", err)
	}
	if err := c.IssueRepoPolicyRefusal("scanner", "o/held", "comment"); err != nil {
		t.Fatalf("comment must not be gated: %v", err)
	}
	if err := c.IssueRepoPolicyRefusal("quality", "o/held", "issue"); err != nil {
		t.Fatalf("quality at L3 refused: %v", err)
	}
	if err := c.IssueRepoPolicyRefusal("scanner", "o/held", "issue"); err == nil {
		t.Fatal("scanner at L3 repo must be refused")
	}
}
