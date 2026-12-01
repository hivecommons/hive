package github

import (
	"context"
	"errors"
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
			exec := func(_ context.Context, _ string, _ []string, args ...string) (string, error) {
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
			got, err := ExemptPushIdentityCheck(context.Background(), "dir", nil, "remote", "topic", head, lane, exec)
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
