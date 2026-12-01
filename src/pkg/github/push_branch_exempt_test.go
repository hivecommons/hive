package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPushBranchExemptPersonIdentity(t *testing.T) {
	const old = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	cases := []struct {
		name, author, committer                                            string
		shallow, logError, truncated, missingRemote, nonFastForward, force bool
		wantPush                                                           bool
	}{
		{name: "lane identities", author: "scanner", committer: "scanner", wantPush: true},
		{name: "another lane", author: "other", committer: "scanner", force: true, wantPush: true},
		{name: "forged author", author: "person", committer: "scanner"},
		{name: "forged committer", author: "scanner", committer: "person"},
		{name: "shallow history", author: "scanner", committer: "scanner", shallow: true},
		{name: "unreadable history", author: "scanner", committer: "scanner", logError: true},
		{name: "truncated history", author: "scanner", committer: "scanner", truncated: true},
		{name: "missing remote head", author: "scanner", committer: "scanner", missingRemote: true},
		{name: "non fast forward", author: "scanner", committer: "scanner", nonFastForward: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "hive.kubestellar.io")
			realPersonPRChecks(t)
			f := &personPRFake{heads: map[string][]map[string]any{"o:scanner/fix-1": {headPRJSON(9, "bob", "User", "merge-method/merge")}}}
			srv := httptest.NewServer(http.HandlerFunc(f.handler))
			t.Cleanup(srv.Close)
			c := pushTestClient(t, srv.URL)
			calls := withPushExec(t, head, nil, "")
			base := pushBranchExec
			pushBranchExec = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
				if len(args) > 0 {
					switch args[0] {
					case "ls-remote":
						if tc.missingRemote {
							return "", nil
						}
						return old + "\trefs/heads/scanner/fix-1\n", nil
					case "rev-parse":
						if len(args) > 1 && args[1] == "--is-shallow-repository" {
							if tc.shallow {
								return "true\n", nil
							}
							return "false\n", nil
						}
					case "log":
						if len(args) > 1 && args[1] == "-z" {
							if tc.logError {
								return "", errors.New("unreadable")
							}
							if tc.truncated {
								return head + "\x00scanner", nil
							}
							identity := func(s string) string {
								if s == "person" {
									return "bob\x00bob@example.com"
								}
								return s + "\x00" + s + "@hive.kubestellar.io"
							}
							return head + "\x00" + identity(tc.author) + "\x00" + identity(tc.committer) + "\x00", nil
						}
					case "merge-base":
						if tc.nonFastForward {
							return "", errors.New("not ancestor")
						}
						return "", nil
					}
				}
				return base(ctx, dir, env, name, args...)
			}
			dir := withPushDir(t)
			path, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner", ForceWithLease: tc.force})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessPushBranchRequestsOnce(context.Background())
			resp := readPushBranchResult(t, path)
			if resp.OK != tc.wantPush {
				t.Fatalf("response = %+v, want push=%v", resp, tc.wantPush)
			}
			for _, call := range *calls {
				if len(call.args) > 1 && call.args[1] == "push" {
					if !tc.wantPush {
						t.Fatalf("unsafe push: %v", call.args)
					}
					if !strings.Contains(strings.Join(call.args, " "), "--force-with-lease=refs/heads/scanner/fix-1:"+old) {
						t.Fatalf("push not bound to checked head: %v", call.args)
					}
					return
				}
			}
			if tc.wantPush {
				t.Fatal("no git push")
			}
		})
	}
}
