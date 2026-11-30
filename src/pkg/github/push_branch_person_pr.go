package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// PersonPRHeadCheck decides whether a relayed push to branch of repo would
// land on the head of a PR a person opened (#20631). get is an
// authenticated GitHub REST GET (an absolute URL in, the body out) and
// apiBase the REST root it serves. It returns the refusal reason, or "" to
// let the push through, and an error when the lookup failed: the relay then
// retries the request, never pushes.
//
// The rule itself lives in crux/proxy (PersonPRBranchRefusal), shared with
// the egress proxy; cmd/hive installs it with the hive's ownership inputs.
type PersonPRHeadCheck func(get func(url string) ([]byte, error), apiBase, repo, branch string) (string, error)

// SetPersonPRHeadCheck installs the person's-PR head check the push-branch
// watcher runs after the default-branch refusal. nil removes it; boot always
// installs one on every client it configures.
func (c *Client) SetPersonPRHeadCheck(fn PersonPRHeadCheck) {
	if c == nil {
		return
	}
	if fn == nil {
		c.personPRHeadCheck.Store(nil)
		return
	}
	c.personPRHeadCheck.Store(&fn)
}

// personPRHeadRefusal runs the installed check for branch of repo
// ("owner/name") with this client's credentials. Without a check installed
// it allows the push.
func (c *Client) personPRHeadRefusal(ctx context.Context, repo, branch string) (string, error) {
	fn := c.personPRHeadCheck.Load()
	if fn == nil || *fn == nil {
		return "", nil
	}
	get := func(u string) ([]byte, error) {
		req, err := c.client.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		var body json.RawMessage
		if _, err := c.client.Do(ctx, req, &body); err != nil {
			return nil, err
		}
		return body, nil
	}
	return (*fn)(get, strings.TrimRight(c.client.BaseURL.String(), "/"), repo, branch)
}
