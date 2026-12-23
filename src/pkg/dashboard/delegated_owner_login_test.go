package dashboard

import (
	"context"
	"errors"
	"testing"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// TestGatherDelegatedPRContext_UsesInjectedOwnerLogin pins
// hivecommons/hive#25018 on the delegated-decision path: Input.OwnerAuthor
// comes from the composition root's grace-aware owner check
// (Dependencies.OwnerLogin), not the bare dashboard.authorized_users list. A
// hub list that came back short drops the owner from authorized_users, but
// the grace-aware check still answers yes, so the owner's PR stays a
// person's PR (never adopted or superseded).
func TestGatherDelegatedPRContext_UsesInjectedOwnerLogin(t *testing.T) {
	// The short list: the owner is no longer in authorized_users.
	cfg := &config.Config{Dashboard: config.DashboardConfig{AuthorizedUsers: []string{"someone-else"}}}
	var asked []string
	s := &Server{deps: &Dependencies{
		Config: cfg,
		OwnerLogin: func(login string) bool {
			asked = append(asked, login)
			return login == "owner"
		},
	}}

	// HiveAuthored skips the contributor-presence read; the nil snapshot then
	// stops the gather right after the author facts are set.
	in := &delegatedecision.Input{Author: "owner", HiveAuthored: true}
	err := s.gatherDelegatedPRContext(context.Background(), "acme/widgets", &gh.PullRequest{Number: gh.Ptr(7)}, in, 0)
	if !errors.Is(err, errDelegatedNoSnapshot) {
		t.Fatalf("gather error = %v, want errDelegatedNoSnapshot", err)
	}
	if !in.OwnerAuthor {
		t.Error("OwnerAuthor = false: the delegated context ignored the injected grace-aware owner check")
	}
	if len(asked) != 1 || asked[0] != "owner" {
		t.Errorf("injected OwnerLogin asked %v, want [owner]", asked)
	}

	// The competing-PR person check asks the same question.
	competitor := &gh.PullRequest{User: &gh.User{Login: gh.Ptr("owner")}}
	if !s.delegatedPersonAuthoredCompetitor(competitor) {
		t.Error("an owner's competing PR must count as a person's under the injected owner check")
	}
}

// TestDelegatedOwnerLogin_FallsBackToAuthorizedUsers: with no injected check
// (bare test deps), the owner question is the dashboard.authorized_users list.
func TestDelegatedOwnerLogin_FallsBackToAuthorizedUsers(t *testing.T) {
	cfg := &config.Config{Dashboard: config.DashboardConfig{AuthorizedUsers: []string{"owner"}}}
	s := &Server{deps: &Dependencies{Config: cfg}}
	if !s.delegatedOwnerLogin("owner") {
		t.Error("owner in authorized_users must count with no injected check")
	}
	if s.delegatedOwnerLogin("stranger") {
		t.Error("a login outside authorized_users must not count with no injected check")
	}
}
