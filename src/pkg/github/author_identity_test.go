package github

import (
	"context"
	"testing"
)

// AuthorIdentity names the GitHub account the agents act as (#20897): the App
// bot with its user id when the hive runs as an App, else the token's own
// account. Both come from the client's existing caches, so no request here.
func TestAuthorIdentityAppBot(t *testing.T) {
	c := &Client{appBotLogin: "hive-app[bot]", appBotUserID: 280983584}
	login, id := c.AuthorIdentity(context.Background())
	if login != "hive-app[bot]" || id != 280983584 {
		t.Fatalf("AuthorIdentity = (%q, %d)", login, id)
	}
}

func TestAuthorIdentityTokenAccount(t *testing.T) {
	c := &Client{selfLogin: "octocat", selfID: 583231}
	login, id := c.AuthorIdentity(context.Background())
	if login != "octocat" || id != 583231 {
		t.Fatalf("AuthorIdentity = (%q, %d)", login, id)
	}
}

func TestAuthorIdentityNilClient(t *testing.T) {
	var c *Client
	if login, id := c.AuthorIdentity(context.Background()); login != "" || id != 0 {
		t.Fatalf("nil client AuthorIdentity = (%q, %d)", login, id)
	}
}
