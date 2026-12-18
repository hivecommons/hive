package proxy

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	exemptPRJSON   = `[{"number":42,"user":{"login":"andy","type":"User"},"labels":[{"name":"merge-method/merge"}]}]`
	otherLane      = "reviewer <reviewer@hive.kubestellar.io>"
	existingOID    = "4444444444444444444444444444444444444444"
	existingOID2   = "5555555555555555555555555555555555555555"
	personNoreply  = "Andy <12345+andy@users.noreply.github.com>"
	forgedLaneName = "scanner <andy@example.com>"
)

// exemptCommit is a commit object with the given parents, and its id.
func exemptCommit(author, committer, msg string, parents ...string) (body, id string) {
	var sb strings.Builder
	sb.WriteString("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n")
	for _, p := range parents {
		fmt.Fprintf(&sb, "parent %s\n", p)
	}
	fmt.Fprintf(&sb, "author %s 1700000000 +0000\ncommitter %s 1700000000 +0000\n\n%s\n", author, committer, msg)
	body = sb.String()
	sum := sha1.Sum([]byte(fmt.Sprintf("commit %d\x00%s", len(body), body)))
	return body, hex.EncodeToString(sum[:])
}

// compareEntry is one commit of a compare answer.
func compareEntry(sha, author, committer string) map[string]any {
	split := func(ident string) map[string]string {
		name, email := splitPushIdent(ident)
		return map[string]string{"name": name, "email": email}
	}
	return map[string]any{"sha": sha, "commit": map[string]any{"author": split(author), "committer": split(committer)}}
}

func compareAnswer(total int, entries ...map[string]any) string {
	return compareAnswerStatus("ahead", total, entries...)
}

func compareAnswerStatus(status string, total int, entries ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"status": status, "total_commits": total, "commits": entries})
	return string(b)
}

// exemptProxy answers the PR list with prs and every compare with compare
// (or compareErr), recording the compare URLs.
func exemptProxy(prs, compare string, compareErr error) (*GitHubProxy, *[]string, *int32) {
	p := newTestProxy()
	var compares []string
	var lists int32
	p.referenceLookup = func(url, token string) ([]byte, error) {
		switch {
		case strings.HasSuffix(url, "/repos/o/r"):
			return []byte(personPRRepoJSON), nil
		case strings.Contains(url, "/pulls?"):
			atomic.AddInt32(&lists, 1)
			return []byte(prs), nil
		case strings.Contains(url, "/compare/"):
			compares = append(compares, url)
			if compareErr != nil {
				return nil, compareErr
			}
			return []byte(compare), nil
		}
		return nil, errors.New("unexpected lookup " + url)
	}
	return p, &compares, &lists
}

// A lane push onto an exempt person's PR adds only commits authored and
// committed by a hive lane; any other identity is refused (#20636).
func TestExemptPersonPRPushIdentity(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	cases := []struct {
		name              string
		author, committer string
		refused           bool
	}{
		{name: "lane authored and committed", author: personPRLane, committer: personPRLane},
		{name: "another lane's identity", author: otherLane, committer: otherLane},
		{name: "authored as the person", author: personPRPerson, committer: personPRLane, refused: true},
		{name: "authored as the person's noreply address", author: personNoreply, committer: personPRLane, refused: true},
		{name: "committed as the person", author: personPRLane, committer: personPRPerson, refused: true},
		{name: "lane name with the person's address", author: forgedLaneName, committer: personPRLane, refused: true},
		{name: "person's name with a lane address", author: "Andy <scanner@hive.kubestellar.io>", committer: personPRLane, refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit, id := exemptCommit(tc.author, tc.committer, personPRSigned, oldOID)
			p, compares, _ := exemptProxy(exemptPRJSON, "", nil)
			body := testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit})
			reason := runPersonPRCheck(t, p, body)
			if (reason != "") != tc.refused {
				t.Fatalf("reason = %q, refused want %v", reason, tc.refused)
			}
			if tc.refused && (!strings.Contains(reason, "#42") || !strings.Contains(reason, id[:12]) || !strings.Contains(reason, mergeMethodMergeLabel)) {
				t.Fatalf("refusal must name the PR, the commit and the label: %q", reason)
			}
			if len(*compares) != 0 {
				t.Fatalf("compared %v for a push whose commits are all in the pack", *compares)
			}
		})
	}
}

// Commits the push builds on that GitHub already has are read with a
// compare from the old head, and judged the same way.
func TestExemptPersonPRPushExistingCommits(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	full := make([]map[string]any, exemptComparePage)
	for i := range full {
		full[i] = compareEntry(fmt.Sprintf("%040x", i+1), personPRLane, personPRLane)
	}
	cases := []struct {
		name       string
		compare    string
		compareErr error
		refused    string // substring; "" allows
	}{
		{name: "existing lane commits", compare: compareAnswer(1, compareEntry(existingOID, personPRLane, personPRLane))},
		{name: "existing commit already behind the old head", compare: compareAnswerStatus("behind", 0), refused: "not a fast-forward"},
		{name: "existing commit diverged from the old head", compare: compareAnswerStatus("diverged", 1, compareEntry(existingOID, personPRLane, personPRLane)), refused: "not a fast-forward"},
		{name: "compare without status", compare: `{"total_commits":0,"commits":[]}`, refused: "status"},
		{name: "existing commit authored by a person", compare: compareAnswer(1, compareEntry(existingOID, personPRPerson, personPRPerson)), refused: "authored by Andy"},
		{name: "truncated compare", compare: compareAnswer(exemptComparePage+1, full...), refused: "more than one page"},
		{name: "compare without total", compare: `{"status":"ahead","commits":[]}`, refused: "total_commits"},
		{name: "unreadable compare", compare: `{`, refused: "unreadable"},
		{name: "compare lookup fails", compareErr: errors.New("GitHub answered 502"), refused: "502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, existingOID)
			p, compares, _ := exemptProxy(exemptPRJSON, tc.compare, tc.compareErr)
			body := testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit})
			reason := runPersonPRCheck(t, p, body)
			if tc.refused == "" && reason != "" {
				t.Fatalf("refused %q, want allowed", reason)
			}
			if tc.refused != "" && (!strings.Contains(reason, tc.refused) || !strings.Contains(reason, "#42")) {
				t.Fatalf("reason = %q, want a refusal containing %q", reason, tc.refused)
			}
			want := "https://api.github.com/repos/o/r/compare/" + oldOID + "..." + existingOID + "?per_page="
			if len(*compares) != 1 || !strings.HasPrefix((*compares)[0], want) {
				t.Fatalf("compares = %v, want one from the old head to %s", *compares, existingOID)
			}
		})
	}
}

// A force push onto an exempt PR head is refused whatever the identities
// (#20933): a lane-authored commit that does not descend from the old head
// rewinds the branch.
func TestExemptPersonPRPushRefusesNonFastForward(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	t.Run("pack-only rewrite never reaches the old head", func(t *testing.T) {
		root, rootID := exemptCommit(personPRLane, personPRLane, personPRSigned)
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, rootID)
		p, compares, _ := exemptProxy(exemptPRJSON, "", nil)
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, root}, [2]any{1, commit}))
		if !strings.Contains(reason, "not a fast-forward") || !strings.Contains(reason, "#42") || len(*compares) != 0 {
			t.Fatalf("reason = %q compares = %v, want the rewrite refused", reason, *compares)
		}
	})
	t.Run("rewind onto an older commit", func(t *testing.T) {
		p, _, _ := exemptProxy(exemptPRJSON, compareAnswerStatus("behind", 0), nil)
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + newOID + " refs/heads/x"}))
		if !strings.Contains(reason, "not a fast-forward") {
			t.Fatalf("reason = %q, want the rewind refused", reason)
		}
	})
	t.Run("fast-forward in the pack still allowed", func(t *testing.T) {
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, oldOID)
		p, _, _ := exemptProxy(exemptPRJSON, "", nil)
		if reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit})); reason != "" {
			t.Fatalf("refused %q, want a fast-forward allowed", reason)
		}
	})
}

// An empty-pack fast-forward of an exempt branch to a commit GitHub already
// has is judged by the compare alone.
func TestExemptPersonPRPushEmptyPackFastForward(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	for name, tc := range map[string]struct {
		compare string
		refused bool
	}{
		"lane commits":   {compare: compareAnswer(1, compareEntry(newOID, personPRLane, personPRLane))},
		"person commits": {compare: compareAnswer(1, compareEntry(newOID, personPRPerson, personPRPerson)), refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			p, compares, _ := exemptProxy(exemptPRJSON, tc.compare, nil)
			reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + newOID + " refs/heads/x"}))
			if (reason != "") != tc.refused {
				t.Fatalf("reason = %q, refused want %v", reason, tc.refused)
			}
			if len(*compares) != 1 || !strings.Contains((*compares)[0], oldOID+"..."+newOID) {
				t.Fatalf("compares = %v, want old...new", *compares)
			}
		})
	}
}

// Fail closed and scope: a branch the push creates, a lane without a git
// identity, and too many existing commits refuse; a delete adds no commit;
// a non-exempt person's PR keeps its plain refusal and never compares.
func TestExemptPersonPRPushFailClosedAndScope(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	t.Run("branch created by the push", func(t *testing.T) {
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned)
		p, _, _ := exemptProxy(exemptPRJSON, "", nil)
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{zeroOID + " " + id + " refs/heads/x"}, [2]any{1, commit}))
		if !strings.Contains(reason, "creates the branch") {
			t.Fatalf("reason = %q, want the create refused", reason)
		}
	})
	t.Run("delete", func(t *testing.T) {
		p, compares, _ := exemptProxy(exemptPRJSON, "", nil)
		cmd := oldOID + " " + zeroOID + " refs/heads/x\x00 report-status"
		if reason := runPersonPRCheck(t, p, []byte(fmt.Sprintf("%04x%s0000", len(cmd)+4, cmd))); reason != "" || len(*compares) != 0 {
			t.Fatalf("reason = %q compares = %v, want a delete allowed unread", reason, *compares)
		}
	})
	t.Run("too many existing commits", func(t *testing.T) {
		parents := make([]string, maxExemptPushBoundaries+1)
		for i := range parents {
			parents[i] = fmt.Sprintf("%040x", i+100)
		}
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, parents...)
		p, compares, _ := exemptProxy(exemptPRJSON, compareAnswer(0), nil)
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit}))
		if !strings.Contains(reason, "more than") || len(*compares) != 0 {
			t.Fatalf("reason = %q compares = %d, want a refusal before any compare", reason, len(*compares))
		}
	})
	t.Run("lane without a git identity", func(t *testing.T) {
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, oldOID)
		p, _, _ := exemptProxy(exemptPRJSON, "", nil)
		body := testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit})
		req := pushReq(body)
		if reason := p.personPRPushRefusal(req, "not a lane!"); !strings.Contains(reason, "identity could not be resolved") {
			t.Fatalf("reason = %q, want a fail-closed refusal", reason)
		}
	})
	t.Run("App bot identity pending", func(t *testing.T) {
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, oldOID)
		p, _, _ := exemptProxy(exemptPRJSON, "", nil)
		p.SetAppBotIdentityFunc(func() (int64, string) { return AppBotIdentityPending, "" })
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit}))
		if !strings.Contains(reason, "identity could not be resolved") {
			t.Fatalf("reason = %q, want a fail-closed refusal", reason)
		}
	})
	t.Run("unreadable pack", func(t *testing.T) {
		_, id := exemptCommit(personPRLane, personPRLane, personPRSigned, oldOID)
		p, _, _ := exemptProxy(exemptPRJSON, "", nil)
		cmd := oldOID + " " + id + " refs/heads/x\x00 report-status"
		body := []byte(fmt.Sprintf("%04x%s0000PACKgarbage", len(cmd)+4, cmd))
		if reason := runPersonPRCheck(t, p, body); !strings.Contains(reason, "could not be read") {
			t.Fatalf("reason = %q, want a fail-closed refusal", reason)
		}
	})
	t.Run("non-exempt person's PR is unchanged", func(t *testing.T) {
		commit, id := exemptCommit(personPRLane, personPRLane, personPRSigned, oldOID)
		p, compares, _ := exemptProxy(personPRJSON, "", nil)
		reason := runPersonPRCheck(t, p, testPushCommands(t, []string{oldOID + " " + id + " refs/heads/x"}, [2]any{1, commit}))
		if !strings.Contains(reason, "may not write to a person's PR branch") || len(*compares) != 0 {
			t.Fatalf("reason = %q compares = %v, want the plain person's-PR refusal", reason, *compares)
		}
	})
}

// ExemptLaneIdentity's table lives in crux/gitidentity (signoff_test.go),
// with the function it tests (#20751).
func TestExemptPushOIDHelpers(t *testing.T) {
	if !isZeroOID(zeroOID) || isZeroOID(oldOID) || isZeroOID("") {
		t.Error("isZeroOID")
	}
	if shortOID("abc") != "abc" || shortOID(oldOID) != oldOID[:12] {
		t.Error("shortOID")
	}
}
