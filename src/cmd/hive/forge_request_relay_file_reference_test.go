package main

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#20789: a comment whose whole body is `@reply-N.md` posts a
// filename, not the reply. The Forgejo spoke's relay posts comments without
// the gh wrapper, so it must refuse that body itself and still post a mention.
func TestForgeRelayRefusesFileReferenceComment(t *testing.T) {
	h := newRelayHarness(t)
	path := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "@reply-6119971561.md", Agent: "worker"})
	h.relay.scanOnce(context.Background())

	if len(h.writer.comments) != 0 {
		t.Fatalf("posted a file-reference comment: %q", h.writer.comments)
	}
	var resp github.IssueResponse
	readRelayResult(t, path, &resp)
	if resp.OK || !strings.Contains(resp.Error, "body looks like a file reference") {
		t.Errorf("resp = %+v, want the file-reference refusal", resp)
	}
	assertExists(t, path+".bad", true)
}

func TestForgeRelayPostsLoneMentionComment(t *testing.T) {
	h := newRelayHarness(t)
	writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "@octocat", Agent: "worker"})
	h.relay.scanOnce(context.Background())

	if len(h.writer.comments) != 1 || h.writer.comments[0] != "@octocat" {
		t.Fatalf("comments = %q, want the mention posted", h.writer.comments)
	}
}
