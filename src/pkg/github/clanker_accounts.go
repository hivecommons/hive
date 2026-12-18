package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ResolveGitHubUser turns a login into its numeric GitHub account ID, for the
// clanker-requested approved-account list (hivecommons/hive#23935). The ID is
// what the policy matches on, so an approved account stays approved after the
// account is renamed. An unknown login is an error, so the dashboard and the
// admin MCP refuse it rather than storing an entry that matches nobody.
func (c *Client) ResolveGitHubUser(ctx context.Context, login string) (int64, string, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return 0, "", errors.New("empty login")
	}
	if c == nil || c.client == nil {
		return 0, "", errors.New("no github client")
	}
	user, _, err := c.client.Users.Get(WithRESTCaller(ctx, "hive:clanker_account"), login)
	if err != nil {
		return 0, "", fmt.Errorf("resolving GitHub login %q: %w", login, err)
	}
	if user == nil || user.GetID() == 0 {
		return 0, "", fmt.Errorf("unknown GitHub login %q", login)
	}
	return user.GetID(), user.GetLogin(), nil
}
