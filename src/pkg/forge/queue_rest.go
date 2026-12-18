package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// queueErrBodyMax bounds the response body kept in a queue API error.
	queueErrBodyMax = 300
	// queueShaDisplayLen is how much of a commit sha names a scratch branch.
	queueShaDisplayLen = 12
	// queueScratchPrefix names the short-lived branches the Gitea, Forgejo and
	// GitLab adapters use to merge a commit through a pull or merge request.
	queueScratchPrefix = "hive/queue-scratch/"
	// queueScratchTitle prefixes the title of those scratch requests so
	// ListQueued never admits one.
	queueScratchTitle = "hive queue: "
	// queueMergeNoticePrefix starts the comment left on a dequeued request.
	queueMergeNoticePrefix = "Removed from the merge queue: "
)

// queueAPIError is a non-2xx response from a queue call.
type queueAPIError struct {
	Status int
	Body   string
}

func (e *queueAPIError) Error() string {
	return fmt.Sprintf("forge: HTTP %d: %s", e.Status, e.Body)
}

// queueStatus returns the HTTP status carried by err, or 0.
func queueStatus(err error) int {
	if ae, ok := err.(*queueAPIError); ok {
		return ae.Status
	}
	return 0
}

// queueREST is the small JSON client the queue adapters share. It is built
// from an existing Forge's base URL, credential and HTTP client, and keeps the
// HTTP status that the Forge write helpers fold into error text.
type queueREST struct {
	root   string // repository root URL, no trailing slash
	header string
	value  string
	hc     *http.Client
}

// do sends one request under root and decodes a JSON response into out.
func (c *queueREST) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.root+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if c.value != "" {
		req.Header.Set(c.header, c.value)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, &queueAPIError{Status: resp.StatusCode, Body: strings.TrimSpace(truncate(string(body), queueErrBodyMax))}
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (c *queueREST) get(ctx context.Context, path string, out any) error {
	_, err := c.do(ctx, http.MethodGet, path, nil, out)
	return err
}

func (c *queueREST) send(ctx context.Context, method, path string, in any) error {
	_, err := c.do(ctx, method, path, in, nil)
	return err
}
