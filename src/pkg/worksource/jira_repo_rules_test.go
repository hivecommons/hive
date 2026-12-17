package worksource

import "testing"

func TestJiraRepoForRules(t *testing.T) {
	s := &jiraSource{cfg: JiraConfig{
		Repo: "org/default",
		RepoRules: []JiraRepoRule{
			{Component: "Billing", Label: "hive", Repo: "org/billing-hive"},
			{Component: "Billing", Repo: "org/billing"},
			{Label: "auth", Repo: "org/auth"},
			{Repo: "org/never"}, // no selector: never matches
		},
	}}
	comps := func(names ...string) []jiraNamed {
		out := make([]jiraNamed, 0, len(names))
		for _, n := range names {
			out = append(out, jiraNamed{Name: n})
		}
		return out
	}
	cases := []struct {
		name string
		f    jiraFields
		want string
	}{
		{"no match falls back", jiraFields{Labels: []string{"x"}}, "org/default"},
		{"component", jiraFields{Components: comps("billing")}, "org/billing"},
		{"component and label, first rule wins", jiraFields{Components: comps("Billing"), Labels: []string{"HIVE"}}, "org/billing-hive"},
		{"label", jiraFields{Labels: []string{"auth"}}, "org/auth"},
		{"component beats later label rule", jiraFields{Components: comps("Billing"), Labels: []string{"auth"}}, "org/billing"},
	}
	for _, c := range cases {
		if got := s.repoFor(c.f); got != c.want {
			t.Errorf("%s: repoFor = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestJiraToIssueUsesComponentRepo(t *testing.T) {
	srv := newJiraServer(t, nil, nil)
	defer srv.Close()
	s := &jiraSource{cfg: JiraConfig{BaseURL: srv.URL, Repo: "org/default", RepoRules: []JiraRepoRule{{Component: "Edge", Repo: "org/edge"}}}}
	iss := s.toIssue(jiraIssue{Key: "CEH-1", Fields: jiraFields{Summary: "s", Components: []jiraNamed{{Name: "Edge"}}}})
	if iss.Repo != "org/edge" {
		t.Fatalf("Repo = %q, want org/edge", iss.Repo)
	}
}
