package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/gitidentity"
)

func TestExemptPushIdentityCheck(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	old, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	lane := gitidentity.SignoffLane{Name: "scanner", Emails: []string{"scanner@hive.kubestellar.io"}}
	valid := head + "\x00scanner\x00scanner@hive.kubestellar.io\x00scanner\x00scanner@hive.kubestellar.io\x00"
	for _, tc := range []struct {
		name, remote, shallow, log string
		fail                       string
		wantOK                     bool
	}{
		{"valid", old + "\trefs/heads/topic\n", "false\n", valid, "", true},
		{"tail-matching remote branch ignored", strings.Repeat("c", 40) + "\trefs/heads/x/refs/heads/topic\n" + old + "\trefs/heads/topic\n", "false\n", valid, "", true},
		{"tail match only", strings.Repeat("c", 40) + "\trefs/heads/x/refs/heads/topic\n", "false\n", valid, "", false},
		{"forged author", old + "\trefs/heads/topic\n", "false\n", strings.Replace(valid, "scanner\x00scanner@", "person\x00scanner@", 1), "", false},
		{"forged committer", old + "\trefs/heads/topic\n", "false\n", strings.TrimSuffix(valid, "scanner@hive.kubestellar.io\x00") + "person@example.com\x00", "", false},
		{"invalid commit ID", old + "\trefs/heads/topic\n", "false\n", strings.Replace(valid, head, "invalid", 1), "", false},
		{"remote failure", "", "false\n", valid, "ls-remote", false},
		{"missing remote", "", "false\n", valid, "", false},
		{"shallow", old + "\trefs/heads/topic\n", "true\n", valid, "", false},
		{"unreadable history", old + "\trefs/heads/topic\n", "false\n", "", "log", false},
		{"truncated history", old + "\trefs/heads/topic\n", "false\n", strings.TrimSuffix(valid, "\x00"), "", false},
		{"excessive history", old + "\trefs/heads/topic\n", "false\n", strings.Repeat(valid, 10001), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := func(_ context.Context, _ string, env []string, args ...string) (string, error) {
				if args[0] == "log" && !envHas(env, "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=core.commitGraph", "GIT_CONFIG_VALUE_1=false", "GIT_NO_REPLACE_OBJECTS=1") {
					t.Fatalf("history walk env %v must disable commit-graph and replace objects", env)
				}
				if args[0] == tc.fail {
					return "", errors.New("unreadable")
				}
				switch args[0] {
				case "ls-remote":
					return tc.remote, nil
				case "rev-parse":
					return tc.shallow, nil
				case "log":
					return tc.log, nil
				default:
					t.Fatalf("unexpected command %v", args)
					return "", nil
				}
			}
			env := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=x"}
			got, err := ExemptPushIdentityCheck(context.Background(), "dir", env, "remote", "topic", head, lane, exec)
			if (err == nil) != tc.wantOK || (tc.wantOK && got != old) {
				t.Fatalf("got %q, %v; want OK=%v", got, err, tc.wantOK)
			}
			wantIdentityError := tc.name == "forged author" || tc.name == "forged committer"
			if errors.Is(err, ErrExemptPushIdentity) != wantIdentityError {
				t.Fatalf("error = %v, want identity error=%v", err, wantIdentityError)
			}
		})
	}
}

func envHas(env []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, e := range env {
			found = found || e == w
		}
		if !found {
			return false
		}
	}
	return true
}

// The GitHub push relay applies ExemptPushIdentityCheck to an exempt
// person's PR (#20751): a non-lane identity is denied, every read failure
// and a non-fast-forward push are retried, and a push is bound to the
// checked remote head.
func TestPushBranchExemptPersonIdentity(t *testing.T) {
	const old = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const head = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	cases := []struct {
		name, author, committer                                                         string
		shallow, logError, remoteError, truncated, missingRemote, nonFastForward, force bool
		wantPush, wantDenied                                                            bool
	}{
		{name: "lane identities", author: "scanner", committer: "scanner", wantPush: true},
		{name: "another lane", author: "other", committer: "scanner", force: true, wantPush: true},
		{name: "forged author", author: "person", committer: "scanner", wantDenied: true},
		{name: "forged committer", author: "scanner", committer: "person", wantDenied: true},
		{name: "shallow history", author: "scanner", committer: "scanner", shallow: true},
		{name: "unreadable history", author: "scanner", committer: "scanner", logError: true},
		{name: "remote failure", author: "scanner", committer: "scanner", remoteError: true},
		{name: "truncated history", author: "scanner", committer: "scanner", truncated: true},
		{name: "missing remote head", author: "scanner", committer: "scanner", missingRemote: true},
		{name: "non fast forward", author: "scanner", committer: "scanner", nonFastForward: true},
		{name: "forced non fast forward", author: "scanner", committer: "scanner", nonFastForward: true, force: true, wantDenied: true},
		{name: "forced fast forward", author: "scanner", committer: "scanner", force: true, wantPush: true},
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
						if tc.remoteError {
							return "", errors.New("connection failed")
						}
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
						joined := strings.Join(env, "\n")
						if !strings.Contains(joined, "GIT_NO_REPLACE_OBJECTS=1") || !strings.Contains(joined, "=core.commitGraph") {
							t.Errorf("fast-forward check reads the agent-owned commit-graph or replace refs: %v", env)
						}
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
			if tc.wantDenied {
				if _, err := os.Stat(path + ".denied"); err != nil {
					t.Fatalf("request not denied: %v", err)
				}
				if !strings.Contains(resp.Error, "authorization denied:") {
					t.Fatalf("response is not an authorization denial: %+v", resp)
				}
			} else if !tc.wantPush {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("failed request was not retained for retry: %v", err)
				}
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
