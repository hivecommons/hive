package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// Bodies the hive's reviewer wrote on the two PRs this fix comes from
// (projectbluefin/gutenprint-printer-app#254, projectbluefin/ps-printer-app#221).
const (
	ownBodyStyleInfo    = "Style, info, non-blocking. The bot wrote the package name as `PyYAML`. Every other entry in this file is lowercase. You can ignore it."
	ownBodyStyleLow     = "**style (low):** `PARENT_RETRY_DELAY=0` is never read: the `prepare-parent` recipe hard-codes `sleep 15` (`Justfile:91`)."
	ownBodyUnlabelledFx = "The PR body says the backoff comes from `PARENT_RETRY_DELAY` (default 15). This line ignores it and always sleeps 15s. Fix:"
)

func ownMarked(body, sev string) string {
	return body + "\n\n" + reviewFindingSeverityMarker + " " + sev + " -->"
}

func TestFreeTextNonBlocking(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{ownBodyStyleInfo, true},
		{ownBodyStyleLow, true},
		{"**docs-currency (info):** the header still names 6.0.3.", true},
		{"Nit: trailing whitespace.", true},
		{"Low, non-blocking. `.github/requirements-ci.txt:3` still says 6.0.3.", true},
		{ownBodyUnlabelledFx, false},
		{"**correctness (high):** x may be nil here.", false},
		{"Blocking: this drops the error. Not a non-blocking note.", false},
		{"Low priority, but this must be fixed before merge.", false},
		{"non-blocking for now, but critical once the flag ships", false},
		{"", false},
		{"A finding.\nnon-blocking on the second line only", false},
	} {
		if got := freeTextNonBlocking(tc.body); got != tc.want {
			t.Errorf("freeTextNonBlocking(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

// typedRawThread is rawThread with each comment's GraphQL author type, time
// and commit kept.
func typedRawThread(id string, resolved, outdated bool, comments ...gqlComment) rawReviewThread {
	t := rawThread(id, resolved, outdated, comments...)
	for i, cmt := range comments {
		t.Comments.Nodes[i].Author.Typename = cmt.AuthorType
		t.Comments.Nodes[i].CreatedAt = cmt.CreatedAt
		t.Comments.Nodes[i].PublishedAt = cmt.PublishedAt
		t.Comments.Nodes[i].OriginalCommit.OID = cmt.Commit
	}
	return t
}

// The pull request the author-reply cases are on: opened by the User
// "author", who answered the hive's note at ownReplyAt. The note was left
// on head0 and the PR's head is now head1.
var (
	ownReplyAt  = time.Date(2026, 11, 27, 16, 59, 0, 0, time.UTC)
	ownAuthorPR = ownThreadsPR{authorLogin: "author", authorType: "User"}
)

// authorReply is the PR author's reply at ownReplyAt plus after.
func authorReply(body string, after time.Duration) gqlComment {
	return gqlComment{Author: "author", AuthorType: "User", Body: body, CreatedAt: ownReplyAt.Add(after)}
}

// approvedPR is ownAuthorPR with the hive's approve of the current head,
// head1, received at ownReplyAt plus after.
func approvedPR(after time.Duration) ownThreadsPR {
	pr := ownAuthorPR
	pr.head, pr.reviewAskedAt = "head1", ownReplyAt.Add(after)
	return pr
}

func TestClassifyOwnReviewThread(t *testing.T) {
	c := testClient(t, "http://unused.invalid")
	c.SetAppBotLogin("hive[bot]")
	// project.ai_author is never the hive's own here: it can be a person.
	c.SetHiveIdentity(HiveIdentity{AIAuthor: "operator", AppLogin: "hive[bot]"})
	own := func(body string) gqlComment { return gqlComment{Author: "hive", AuthorType: "Bot", Body: body} }
	low := own(ownMarked("a note", "low"))
	low.Commit = "head0"
	onHead := func(sha string) gqlComment {
		note := low
		note.Commit = sha
		return note
	}
	addressed := authorReply("Addressed in 0bb2918: the header names the new version.", 0)
	stranger := gqlComment{Author: "maintainer", AuthorType: "User", Body: "keep this open", CreatedAt: ownReplyAt.Add(time.Minute)}
	// drafted is the author's reply written inside a pending review at
	// ownReplyAt and published an hour later.
	drafted := authorReply("Addressed in 0bb2918.", 0)
	drafted.PublishedAt = ownReplyAt.Add(time.Hour)
	// truncated is a thread GitHub says holds more comments than were read.
	truncated := func(th rawReviewThread, total int) rawReviewThread {
		th.Comments.TotalCount = total
		return th
	}
	// ghost is a comment whose author GitHub no longer names.
	ghost := func(typ string) gqlComment { return gqlComment{AuthorType: typ, Body: "done"} }
	for _, tc := range []struct {
		name    string
		thread  rawReviewThread
		blockAt string
		// pr is what is known of the pull request; the zero value (no
		// author, no approval) is the rule before the author-reply case.
		pr   ownThreadsPR
		want ownThreadClass
	}{
		{name: "marked low", thread: typedRawThread("A", false, false, own(ownMarked("a note", "low"))), want: ownThreadNonBlocking},
		{name: "marked info, prose says fix", thread: typedRawThread("A", false, false, own(ownMarked(ownBodyUnlabelledFx, "info"))), want: ownThreadNonBlocking},
		{name: "marked high, prose says non-blocking", thread: typedRawThread("A", false, false, own(ownMarked(ownBodyStyleInfo, "high"))), want: ownThreadBlocking},
		{name: "marked unmatched, prose says non-blocking", thread: typedRawThread("A", false, false, own(ownMarked(ownBodyStyleInfo, reviewFindingSeverityUnmatched))), want: ownThreadBlocking},
		{name: "marked required", thread: typedRawThread("A", false, false, own(ownMarked("x", "required"))), blockAt: "P1", want: ownThreadBlocking},
		{name: "marked high, outdated", thread: typedRawThread("A", false, true, own(ownMarked("x", "high"))), want: ownThreadBlocking},
		{name: "legacy unlabelled, outdated", thread: typedRawThread("A", false, true, own(ownBodyUnlabelledFx)), want: ownThreadBlocking},
		{name: "legacy style (low)", thread: typedRawThread("A", false, false, own(ownBodyStyleLow)), want: ownThreadNonBlocking},
		{name: "legacy unlabelled", thread: typedRawThread("A", false, false, own(ownBodyUnlabelledFx)), want: ownThreadBlocking},
		{name: "medium, no block_at", thread: typedRawThread("A", false, false, own(ownMarked("x", "medium"))), want: ownThreadBlocking},
		{name: "medium below P1", thread: typedRawThread("A", false, false, own(ownMarked("x", "medium"))), blockAt: "P1", want: ownThreadNonBlocking},
		{name: "high at P1", thread: typedRawThread("A", false, false, own(ownMarked("x", "high"))), blockAt: "P1", want: ownThreadBlocking},
		{name: "low at P3", thread: typedRawThread("A", false, false, own(ownMarked("x", "low"))), blockAt: "P3", want: ownThreadBlocking},
		{name: "legacy at P3", thread: typedRawThread("A", false, false, own(ownBodyStyleInfo)), blockAt: "P3", want: ownThreadBlocking},
		{name: "REST-spelled bot login", thread: typedRawThread("A", false, false, gqlComment{Author: "hive[bot]", AuthorType: "Bot", Body: ownBodyStyleInfo}), want: ownThreadNonBlocking},
		{name: "app login without a type", thread: typedRawThread("A", false, false, gqlComment{Author: "hive[bot]", Body: ownBodyStyleInfo}), want: ownThreadOther},
		{name: "a user named like the app", thread: typedRawThread("A", false, false, gqlComment{Author: "hive", AuthorType: "User", Body: ownBodyStyleInfo}), want: ownThreadOther},
		{name: "project.ai_author", thread: typedRawThread("A", false, false, gqlComment{Author: "operator", AuthorType: "User", Body: ownBodyStyleInfo}), want: ownThreadOther},
		{name: "person's thread", thread: typedRawThread("A", false, true, gqlComment{Author: "maintainer", AuthorType: "User", Body: "Nit: rename this."}), want: ownThreadOther},
		{name: "review bot's thread", thread: typedRawThread("A", false, false, gqlComment{Author: "chatgpt-codex-connector", AuthorType: "Bot", Body: "Low, non-blocking."}), want: ownThreadOther},
		{name: "hive thread a person answered", thread: typedRawThread("A", false, true, own(ownBodyStyleInfo), gqlComment{Author: "author", AuthorType: "User", Body: "I disagree"}), want: ownThreadAnswered},
		{name: "hive thread ai_author answered", thread: typedRawThread("A", false, false, own(ownBodyStyleInfo), gqlComment{Author: "operator", AuthorType: "User", Body: "ok"}), want: ownThreadAnswered},
		{name: "hive thread the hive answered", thread: typedRawThread("A", false, false, own(ownBodyStyleInfo), own("done")), want: ownThreadNonBlocking},
		// The author-reply rule: the PR author's reply, and nobody else's,
		// on a non-blocking note that was acted on.
		{name: "author replied, outdated", thread: typedRawThread("A", false, true, low, addressed), pr: ownAuthorPR, want: ownThreadAuthorAnswered},
		{name: "author replied, legacy prose note, outdated", thread: typedRawThread("A", false, true, own(ownBodyStyleLow), addressed), pr: ownAuthorPR, want: ownThreadAuthorAnswered},
		{name: "author replied, login in another case", thread: typedRawThread("A", false, true, low, gqlComment{Author: "AUTHOR", AuthorType: "User", Body: "done"}), pr: ownAuthorPR, want: ownThreadAuthorAnswered},
		{name: "author replied, then the hive", thread: typedRawThread("A", false, true, low, addressed, own("thanks")), pr: ownAuthorPR, want: ownThreadAuthorAnswered},
		{name: "bot author replied, outdated", thread: typedRawThread("A", false, true, low, gqlComment{Author: "renovate", AuthorType: "Bot", Body: "rebased"}), pr: ownThreadsPR{authorLogin: "renovate", authorType: "Bot"}, want: ownThreadAuthorAnswered},
		{name: "author replied, approved after the reply", thread: typedRawThread("A", false, false, low, addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAuthorAnswered},
		{name: "author replied, approved after the reply, note left on that head in another case", thread: typedRawThread("A", false, false, onHead("HEAD1"), addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, approved after the reply, note left on that head", thread: typedRawThread("A", false, false, onHead("head1"), addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, approved after the reply, note commit unknown", thread: typedRawThread("A", false, false, onHead(""), addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, approved after the reply, head not confirmed", thread: typedRawThread("A", false, false, low, addressed), pr: ownThreadsPR{authorLogin: "author", authorType: "User", reviewAskedAt: ownReplyAt.Add(10 * time.Minute)}, want: ownThreadAnswered},
		{name: "author replied, no evidence", thread: typedRawThread("A", false, false, low, addressed), pr: ownAuthorPR, want: ownThreadAnswered},
		{name: "author replied, approved before the reply", thread: typedRawThread("A", false, false, low, addressed), pr: approvedPR(-10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, approved at the reply's time", thread: typedRawThread("A", false, false, low, addressed), pr: approvedPR(0), want: ownThreadAnswered},
		{name: "author replied twice, approved between", thread: typedRawThread("A", false, false, low, addressed, authorReply("one more question", time.Hour)), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author reply with no time, approved", thread: typedRawThread("A", false, false, low, gqlComment{Author: "author", AuthorType: "User", Body: "done"}), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied on a blocking finding", thread: typedRawThread("A", false, true, own(ownMarked("x is nil here", "high")), addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied on a security note", thread: typedRawThread("A", false, true, own(ownMarked(ownBodyStyleInfo, reviewFindingSeveritySecurity)), addressed), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, block_at P3", thread: typedRawThread("A", false, true, low, addressed), blockAt: "P3", pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "another account replied, outdated and approved", thread: typedRawThread("A", false, true, low, stranger), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author then another account", thread: typedRawThread("A", false, true, low, addressed, stranger), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "another account then the author", thread: typedRawThread("A", false, true, low, stranger, authorReply("done", time.Hour)), pr: approvedPR(2 * time.Hour), want: ownThreadAnswered},
		{name: "a bot named like the author", thread: typedRawThread("A", false, true, low, gqlComment{Author: "author", AuthorType: "Bot", Body: "done"}), pr: ownAuthorPR, want: ownThreadAnswered},
		{name: "author reply with no actor type", thread: typedRawThread("A", false, true, low, gqlComment{Author: "author", Body: "done"}), pr: ownThreadsPR{authorLogin: "author"}, want: ownThreadAnswered},
		// A reply drafted in a pending review counts from when it was
		// published, not from when it was written.
		{name: "author reply published after the approve, written before it", thread: typedRawThread("A", false, false, low, drafted), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author reply published before the approve", thread: typedRawThread("A", false, false, low, drafted), pr: approvedPR(2 * time.Hour), want: ownThreadAuthorAnswered},
		// More comments than were read: a later reply may be anyone's.
		{name: "own note, more comments than read", thread: truncated(typedRawThread("A", false, false, low, own("done")), 51), want: ownThreadAnswered},
		{name: "author replied, outdated, more comments than read", thread: truncated(typedRawThread("A", false, true, low, addressed), 3), pr: approvedPR(10 * time.Minute), want: ownThreadAnswered},
		{name: "author replied, outdated, every comment read", thread: truncated(typedRawThread("A", false, true, low, addressed), 2), pr: ownAuthorPR, want: ownThreadAuthorAnswered},
		{name: "person's thread, more comments than read", thread: truncated(typedRawThread("A", false, false, gqlComment{Author: "maintainer", AuthorType: "User", Body: "Nit: rename this."}), 51), want: ownThreadOther},
		// A deleted author has no login: it is never the PR's author, even
		// when the PR's author is unnamed too.
		{name: "deleted author replied, PR author unnamed, no types", thread: typedRawThread("A", false, true, low, ghost("")), pr: ownThreadsPR{}, want: ownThreadAnswered},
		{name: "deleted author replied, PR author unnamed, same type", thread: typedRawThread("A", false, true, low, ghost("User")), pr: ownThreadsPR{authorType: "User"}, want: ownThreadAnswered},
		// A PR the hive's App opened: its replies are the hive's own, so the
		// thread stays plainly non-blocking and needs no signal.
		{name: "hive-authored PR, the hive replied, not outdated", thread: typedRawThread("A", false, false, low, own("Addressed in 0bb2918.")), pr: ownThreadsPR{authorLogin: "hive", authorType: "Bot"}, want: ownThreadNonBlocking},
		{name: "person's thread the author replied in", thread: typedRawThread("A", false, true, gqlComment{Author: "maintainer", AuthorType: "User", Body: "Nit: rename this."}, addressed), pr: approvedPR(10 * time.Minute), want: ownThreadOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyOwnReviewThread(tc.thread, c.isOwnThreadAuthor, tc.blockAt, tc.pr); got != tc.want {
				t.Fatalf("class = %v, want %v", got, tc.want)
			}
		})
	}
	// No App identity: nothing is the hive's own.
	noApp := testClient(t, "http://unused.invalid")
	noApp.SetHiveIdentity(HiveIdentity{AIAuthor: "operator"})
	if got := classifyOwnReviewThread(typedRawThread("A", false, false, gqlComment{Author: "operator", AuthorType: "User", Body: ownBodyStyleInfo}), noApp.isOwnThreadAuthor, "", ownThreadsPR{}); got != ownThreadOther {
		t.Fatalf("without an App login: class = %v, want other", got)
	}
}

func TestIsUnresolvedConversationsError(t *testing.T) {
	gql := &graphQLErrors{Errors: []graphQLError{{Type: "UNPROCESSABLE", Message: "Pull request All comments must be resolved."}}}
	rest := &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusMethodNotAllowed}, Message: "Repository rule violations found\n\nAll comments must be resolved."}
	// GitHub's other enqueue wording for the same rule. It did not match, so
	// the refusal came back as an uncertain outcome and was retried on every
	// sweep.
	gqlConversation := &graphQLErrors{Errors: []graphQLError{{Type: "UNPROCESSABLE", Message: "Pull request A conversation must be resolved before this pull request can be merged."}}}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{gql, true},
		{effects.NotApplied(gql), true},
		{fmt.Errorf("effect outcome uncertain, reconciliation required: %w", gql), true},
		{rest, true},
		{fmt.Errorf("merging PR: %w", rest), true},
		{errors.New("graphql: UNPROCESSABLE: Pull request All comments must be resolved"), true},
		{gqlConversation, true},
		{effects.NotApplied(gqlConversation), true},
		{fmt.Errorf("effect outcome uncertain, reconciliation required: %w", gqlConversation), true},
		{errors.New("effect outcome uncertain, reconciliation required: " + gqlConversation.Error()), true},
		{&gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusMethodNotAllowed}, Message: "Repository rule violations found\n\nA conversation must be resolved before this pull request can be merged."}, true},
		{errors.New("graphql: UNPROCESSABLE: Pull request All conversations must be resolved"), true},
		{&graphQLErrors{Errors: []graphQLError{{Type: "UNPROCESSABLE", Message: "Pull request is in clean status"}}}, false},
		{errors.New("expectedHeadOid mismatch"), false},
		{&graphQLErrors{Errors: []graphQLError{{Type: "UNPROCESSABLE", Message: "Pull request Required status check \"build\" is expected."}}}, false},
		{&gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusMethodNotAllowed}, Message: "Repository rule violations found\n\nChanges must be made through the merge queue"}, false},
		{nil, false},
	} {
		if got := IsUnresolvedConversationsError(tc.err); got != tc.want {
			t.Errorf("IsUnresolvedConversationsError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func ownThreadsMock(threads ...*gqlThread) *gqlMock {
	m := newGQLMock()
	for _, th := range threads {
		th.PRNumber, th.RepoOwner, th.RepoName = 9, "o", "r"
		m.add(th)
	}
	return m
}

func ownThreadsClient(t *testing.T, m *gqlMock) *Client {
	t.Helper()
	srv := httptest.NewServer(m.handler(t))
	t.Cleanup(srv.Close)
	return reviewThreadTestClient(t, srv.URL, config.ReviewBotsConfig{})
}

// The merge lanes' path: with only the hive's own non-blocking threads open
// (marked, or labelled in prose before the marker existed), every one is
// resolved and the PR is cleared; resolved threads are left alone.
func TestResolveOwnReviewThreadsForMerge_AllOwn(t *testing.T) {
	m := ownThreadsMock(
		&gqlThread{ID: "T-info", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleInfo}}},
		&gqlThread{ID: "T-low", Outdated: true, Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleLow}}},
		&gqlThread{ID: "T-marked", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked("rename", "low")}}},
		&gqlThread{ID: "T-done", Resolved: true, Comments: []gqlComment{{Author: "maintainer", AuthorType: "User", Body: "blocking"}}},
	)
	c := ownThreadsClient(t, m)
	out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Cleared() || out.NeedsPerson() || out.Unresolved != 3 || out.Resolved != 3 {
		t.Fatalf("outcome = %+v, want all three open threads resolved", out)
	}
	got := append([]string(nil), m.resolved...)
	slices.Sort(got)
	if want := []string{"T-info", "T-low", "T-marked"}; !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
}

// The PR GitHub refused with "A conversation must be resolved before this
// pull request can be merged.": the only open thread was the hive's own
// outdated low note. It is resolved and the PR is cleared.
func TestResolveOwnReviewThreadsForMerge_OnlyOutdatedOwnNote(t *testing.T) {
	m := ownThreadsMock(
		&gqlThread{ID: "T-low", Outdated: true, Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked(ownBodyStyleLow, "low")}}},
		&gqlThread{ID: "T-done", Resolved: true, Comments: []gqlComment{{Author: "maintainer", AuthorType: "User", Body: "Nit: rename."}}},
	)
	c := ownThreadsClient(t, m)
	out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Cleared() || out.Unresolved != 1 || out.Resolved != 1 || !slices.Equal(m.resolved, []string{"T-low"}) {
		t.Fatalf("outcome = %+v resolved=%v, want the one outdated hive note resolved", out, m.resolved)
	}
}

// Any thread the hive may not resolve leaves the PR exactly as it was, and
// the outcome says what is in the way.
func TestResolveOwnReviewThreadsForMerge_LeavesOthersAlone(t *testing.T) {
	ownNote := func() *gqlThread {
		return &gqlThread{ID: "T-own", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleInfo}}}
	}
	for _, tc := range []struct {
		name  string
		other *gqlThread
		check func(OwnReviewThreadsOutcome) bool
	}{
		{"person's thread", &gqlThread{ID: "T-x", Comments: []gqlComment{{Author: "maintainer", AuthorType: "User", Body: "Nit: rename."}}},
			func(o OwnReviewThreadsOutcome) bool { return o.Others == 1 }},
		{"review bot's thread", &gqlThread{ID: "T-x", Comments: []gqlComment{{Author: "chatgpt-codex-connector", AuthorType: "Bot", Body: "![P2 Badge] low"}}},
			func(o OwnReviewThreadsOutcome) bool { return o.Others == 1 }},
		{"blocking hive finding", &gqlThread{ID: "T-x", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked("x is nil here", "high")}}},
			func(o OwnReviewThreadsOutcome) bool { return o.OwnBlocking == 1 }},
		// A Renovate branch the bot regenerated: the finding is outdated,
		// but nothing says it was non-blocking, and this lane may have
		// merged with no approving review at all.
		{"outdated blocking hive finding", &gqlThread{ID: "T-x", Outdated: true, Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked("pin is unsigned", "high")}}},
			func(o OwnReviewThreadsOutcome) bool { return o.OwnBlocking == 1 }},
		{"outdated unlabelled hive finding", &gqlThread{ID: "T-x", Outdated: true, Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyUnlabelledFx}}},
			func(o OwnReviewThreadsOutcome) bool { return o.OwnBlocking == 1 }},
		{"new comment no finding matched", &gqlThread{ID: "T-x", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked(ownBodyStyleInfo, reviewFindingSeverityUnmatched)}}},
			func(o OwnReviewThreadsOutcome) bool { return o.OwnBlocking == 1 }},
		{"hive thread a person answered", &gqlThread{ID: "T-x", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleInfo}, {Author: "author", AuthorType: "User", Body: "not fixing"}}},
			func(o OwnReviewThreadsOutcome) bool { return o.OwnAnswered == 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ownThreadsMock(ownNote(), tc.other)
			c := ownThreadsClient(t, m)
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Resolved != 0 || out.Cleared() || !out.NeedsPerson() || len(m.resolved) != 0 || out.Skipped != "not-every-thread-resolvable" || !tc.check(out) {
				t.Fatalf("outcome = %+v resolved=%v, want nothing resolved", out, m.resolved)
			}
		})
	}
}

// ownAuthorPRThread is the hive's own note, left on head0, with replies, on
// a pull request by the User "author" whose head is now "head1".
func ownAuthorPRThread(id string, outdated bool, note string, replies ...gqlComment) *gqlThread {
	comments := append([]gqlComment{{Author: "hive", AuthorType: "Bot", Body: note, Commit: "head0"}}, replies...)
	return &gqlThread{ID: id, Outdated: outdated, Comments: comments, PRAuthor: "author", PRAuthorType: "User", HeadSHA: "head1"}
}

// collectOwnThreadAudits returns every audit entry c writes from here on.
func collectOwnThreadAudits(c *Client) *[]string {
	var mu sync.Mutex
	audits := &[]string{}
	c.SetAttributionAudit(func(action, detail, agent string) {
		mu.Lock()
		defer mu.Unlock()
		*audits = append(*audits, action+" "+detail)
	})
	return audits
}

// The PR this rule comes from: the only open thread is the hive's own
// outdated low note, the PR's author answered it "Addressed in <sha>" after
// pushing the fix, and the hive's review of that head approves. The reply
// used to leave the thread for a person (own_answered 1, parked at 085). It
// is now resolved, counted as own_author_answered, and audited with the
// rule that admitted it.
func TestResolveOwnReviewThreadsForMerge_AuthorRepliedAndNoteActedOn(t *testing.T) {
	low := ownMarked("**docs-currency (low):** the header still names 6.0.3.", "low")
	addressed := authorReply("Addressed in 0bb2918: the header names the new version.", 0)
	approved := OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(10 * time.Minute)}
	for _, tc := range []struct {
		name     string
		thread   *gqlThread
		evidence OwnThreadsEvidence
	}{
		{"outdated, head approved", ownAuthorPRThread("T-low", true, low, addressed), approved},
		{"outdated, no verdict known", ownAuthorPRThread("T-low", true, low, addressed), OwnThreadsEvidence{}},
		{"outdated, approve is older than the reply", ownAuthorPRThread("T-low", true, low, addressed), OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(-time.Hour)}},
		{"not outdated, head approved after the reply", ownAuthorPRThread("T-low", false, low, addressed), approved},
		{"not outdated, head approved, head spelled in another case", ownAuthorPRThread("T-low", false, low, addressed), OwnThreadsEvidence{HeadSHA: " HEAD1 ", HeadReviewAskedAt: approved.HeadReviewAskedAt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ownThreadsMock(tc.thread)
			c := ownThreadsClient(t, m)
			audits := collectOwnThreadAudits(c)
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, tc.evidence)
			if err != nil {
				t.Fatal(err)
			}
			if !out.Cleared() || out.NeedsPerson() || out.Unresolved != 1 || out.Resolvable != 1 || out.Resolved != 1 || out.OwnAuthorAnswered != 1 || out.OwnAnswered != 0 || !slices.Equal(m.resolved, []string{"T-low"}) {
				t.Fatalf("outcome = %+v resolved=%v, want the author-answered note resolved and counted", out, m.resolved)
			}
			if n := auditsWith(*audits, AuditActionPRReviewed, "state=thread_resolved", "thread=T-low", "trigger=merge-refused-unresolved-conversations", "rule="+ownThreadsAuthorReplyRule); n != 1 {
				t.Fatalf("resolve audits naming the rule = %d, want 1: %q", n, *audits)
			}
		})
	}
}

// What the author-reply rule does not cover stays as it was: nothing is
// resolved, the thread counts as own_answered, and a person is needed.
func TestResolveOwnReviewThreadsForMerge_AuthorReplyNotEnough(t *testing.T) {
	low := ownMarked("**docs-currency (low):** the header still names 6.0.3.", "low")
	addressed := authorReply("Addressed in 0bb2918: the header names the new version.", 0)
	stranger := gqlComment{Author: "maintainer", AuthorType: "User", Body: "keep this open", CreatedAt: ownReplyAt.Add(time.Minute)}
	approved := OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(10 * time.Minute)}
	// noteOn moves the note in th to the commit sha ("" is unknown).
	noteOn := func(th *gqlThread, sha string) *gqlThread {
		th.Comments[0].Commit = sha
		return th
	}
	// drafted is the author's reply written inside a pending review at
	// ownReplyAt and published an hour later, after the approve.
	drafted := authorReply("Addressed in 0bb2918.", 0)
	drafted.PublishedAt = ownReplyAt.Add(time.Hour)
	// moreThanRead makes GitHub report 51 comments in th, more than the
	// page the query reads.
	moreThanRead := func(th *gqlThread) *gqlThread {
		th.TotalComments = 51
		return th
	}
	for _, tc := range []struct {
		name     string
		thread   *gqlThread
		evidence OwnThreadsEvidence
	}{
		{"reply from another account", ownAuthorPRThread("T-x", true, low, stranger), approved},
		{"not outdated, the approved head is the one the note is on", noteOn(ownAuthorPRThread("T-x", false, low, addressed), "head1"), approved},
		{"not outdated, head approved, the note's commit is unknown", noteOn(ownAuthorPRThread("T-x", false, low, addressed), ""), approved},
		{"author then another account", ownAuthorPRThread("T-x", true, low, addressed, stranger), approved},
		{"not outdated, no verdict known", ownAuthorPRThread("T-x", false, low, addressed), OwnThreadsEvidence{}},
		{"not outdated, head approved before the reply", ownAuthorPRThread("T-x", false, low, addressed), OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(-time.Hour)}},
		{"not outdated, reply written before the approve but published after it", ownAuthorPRThread("T-x", false, low, drafted), approved},
		{"outdated, more comments than were read", moreThanRead(ownAuthorPRThread("T-x", true, low, addressed)), approved},
		{"not outdated, the approve is for another head", ownAuthorPRThread("T-x", false, low, addressed), OwnThreadsEvidence{HeadSHA: "head0", HeadReviewAskedAt: approved.HeadReviewAskedAt}},
		{"not outdated, approve with no head named", ownAuthorPRThread("T-x", false, low, addressed), OwnThreadsEvidence{HeadReviewAskedAt: approved.HeadReviewAskedAt}},
		{"blocking finding the author answered", ownAuthorPRThread("T-x", true, ownMarked("x is nil here", "high"), addressed), approved},
		{"unmatched comment the author answered", ownAuthorPRThread("T-x", true, ownMarked(ownBodyStyleInfo, reviewFindingSeverityUnmatched), addressed), approved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ownThreadsMock(tc.thread)
			c := ownThreadsClient(t, m)
			audits := collectOwnThreadAudits(c)
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, tc.evidence)
			if err != nil {
				t.Fatal(err)
			}
			if out.Resolved != 0 || out.Cleared() || !out.NeedsPerson() || out.Unresolved != 1 || out.OwnAnswered != 1 || out.OwnAuthorAnswered != 0 || out.Resolvable != 0 || len(m.resolved) != 0 || len(*audits) != 0 {
				t.Fatalf("outcome = %+v resolved=%v audits=%q, want the thread left for a person as own_answered", out, m.resolved, *audits)
			}
		})
	}
}

// The author-reply rule is one more kind of resolvable thread, under the
// same all-or-nothing rule: beside the hive's plain note both are resolved
// and only the answered one is counted and audited under the rule; beside a
// person's thread nothing is resolved, and the count still says one thread
// qualified.
func TestResolveOwnReviewThreadsForMerge_AuthorReplyBesideOtherThreads(t *testing.T) {
	low := ownMarked("rename", "low")
	answered := func() *gqlThread {
		return ownAuthorPRThread("T-answered", true, low, authorReply("Addressed in 0bb2918.", 0))
	}

	m := ownThreadsMock(answered(), &gqlThread{ID: "T-plain", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: low}}})
	c := ownThreadsClient(t, m)
	audits := collectOwnThreadAudits(c)
	out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Cleared() || out.Resolvable != 2 || out.Resolved != 2 || out.OwnAuthorAnswered != 1 {
		t.Fatalf("outcome = %+v, want both resolved and one counted under the author-reply rule", out)
	}
	if n := auditsWith(*audits, "state=thread_resolved", "rule="+ownThreadsAuthorReplyRule); n != 1 || auditsWith(*audits, "state=thread_resolved", "thread=T-answered", "rule="+ownThreadsAuthorReplyRule) != 1 {
		t.Fatalf("audits naming the rule = %d, want only T-answered: %q", n, *audits)
	}
	if n := auditsWith(*audits, "state=thread_resolved"); n != 2 {
		t.Fatalf("resolve audits = %d, want 2: %q", n, *audits)
	}

	m = ownThreadsMock(answered(), &gqlThread{ID: "T-person", Comments: []gqlComment{{Author: "maintainer", AuthorType: "User", Body: "Nit: rename."}}})
	c = ownThreadsClient(t, m)
	out, err = c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Resolved != 0 || len(m.resolved) != 0 || !out.NeedsPerson() || out.Others != 1 || out.OwnAuthorAnswered != 1 || out.OwnAnswered != 0 || out.Skipped != "not-every-thread-resolvable" {
		t.Fatalf("beside a person's thread: outcome = %+v resolved=%v, want nothing resolved", out, m.resolved)
	}
}

func TestResolveOwnReviewThreadsPaused(t *testing.T) {
	m := ownThreadsMock(&gqlThread{ID: "T-own", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleInfo}}})
	c := ownThreadsClient(t, m)
	c.SetRepoPausedFunc(func(string) bool { return true })
	if out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{}); err != nil || out.Skipped != "paused" || m.queryCount() != 0 {
		t.Fatalf("paused: %+v %v queries=%d", out, err, m.queryCount())
	}
}

// review.severity.block_at: P3 (every finding blocks) is the opt-out: no
// hive thread is non-blocking, marked or prose-labelled, so nothing is
// resolved and the outcome needs a person (the lane parks at 085). The same
// threads under the default line are all resolved.
func TestResolveOwnReviewThreadsForMerge_BlockAtP3ResolvesNothing(t *testing.T) {
	threads := func() []*gqlThread {
		return []*gqlThread{
			{ID: "T-marked-info", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked("typo", "info")}}},
			{ID: "T-marked-low", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownMarked("rename", "low")}}},
			{ID: "T-legacy", Comments: []gqlComment{{Author: "hive", AuthorType: "Bot", Body: ownBodyStyleInfo}}},
		}
	}
	for _, blockAt := range []string{"P3", ""} {
		m := ownThreadsMock(threads()...)
		c := ownThreadsClient(t, m)
		c.SetReviewBacklogRouting(func() ReviewBacklogRouting {
			return ReviewBacklogRouting{Severity: config.ReviewSeverityConfig{BlockAt: blockAt}}
		})
		out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, OwnThreadsEvidence{})
		if err != nil {
			t.Fatal(err)
		}
		if blockAt == "P3" {
			if out.Resolved != 0 || len(m.resolved) != 0 || out.OwnBlocking != 3 || !out.NeedsPerson() || out.Cleared() {
				t.Fatalf("block_at P3: outcome = %+v resolved=%v, want nothing resolved and a park", out, m.resolved)
			}
			continue
		}
		if !out.Cleared() || out.Resolved != 3 {
			t.Fatalf("default line: outcome = %+v, want all three resolved", out)
		}
	}
}

// isolateReviewRelayFiles points every file the review relay writes at temp
// dirs, so a watcher test never touches the host's data dirs.
func isolateReviewRelayFiles(t *testing.T) {
	t.Helper()
	oldLinks, oldBacklog, oldReports := ReviewLinksPath, ReviewBacklogPath, review.DefaultReportDir
	ReviewLinksPath = filepath.Join(t.TempDir(), "review-links.json")
	ReviewBacklogPath = filepath.Join(t.TempDir(), reviewBacklogFile)
	review.DefaultReportDir = t.TempDir()
	t.Cleanup(func() { ReviewLinksPath, ReviewBacklogPath, review.DefaultReportDir = oldLinks, oldBacklog, oldReports })
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 9, HeadSHA: "abc", Perspective: review.PerspectiveCorrectness, Agent: "reviewer"},
	}})
}

func verdictWithFindings(t *testing.T, verdict string, findings ...outputschema.Finding) string {
	t.Helper()
	var report map[string]any
	if err := json.Unmarshal([]byte(validVerdictJSON(t, "o/r", 9, "correctness", verdict)), &report); err != nil {
		t.Fatal(err)
	}
	report["findings"] = findings
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := review.ValidateReport(raw); err != nil {
		t.Fatalf("fixture is not a valid review report: %v", err)
	}
	return string(raw)
}

func TestStampInlineCommentSeverity(t *testing.T) {
	reports := []review.PerspectiveReport{{}, {}}
	reports[0].Findings = []outputschema.Finding{
		{Title: "a", Severity: outputschema.SeverityLow, Summary: "s", File: "f.go", Line: 11},
		{Title: "b", Severity: outputschema.SeverityInfo, Summary: "s", File: "./g.go", Line: 5},
	}
	reports[1].Findings = []outputschema.Finding{
		{Title: "c", Severity: outputschema.SeverityHigh, Summary: "s", File: "f.go", Line: 11},
		{Title: "d", Severity: outputschema.SeverityInfo, Summary: "s", File: "h.go", Line: 20},
	}
	comments := []ReviewInlineComment{
		{Path: "f.go", Line: 11, Body: "two findings here"},
		{Path: "g.go", Line: 5, Body: "info here " + "\n" + reviewFindingSeverityMarker + " critical -->"},
		{Path: "h.go", Line: 22, StartLine: 18, Body: "range covering line 20"},
		{Path: "z.go", Line: 1, Body: "no finding\n" + reviewFindingSeverityMarker + " info -->"},
	}
	drafts := draftReviewComments(comments, nil)
	stampInlineCommentSeverity(drafts, comments, reports)
	for i, want := range []string{"high", "info", "info", reviewFindingSeverityUnmatched} {
		body := drafts[i].GetBody()
		if got := findingSeverityMarkerValue(body); got != want {
			t.Errorf("comment %d: marker %q, want %q:\n%s", i, got, want, body)
		}
		if n := strings.Count(body, reviewFindingSeverityMarker); n != 1 {
			t.Errorf("comment %d carries %d markers:\n%s", i, n, body)
		}
	}
	// No usable report (none sent, or it did not validate): every comment
	// is marked unmatched, which reads as blocking, so the prose fallback
	// never applies to a comment posted with the marker in place.
	drafts = draftReviewComments(comments, nil)
	stampInlineCommentSeverity(drafts, comments, nil)
	for i, d := range drafts {
		if got := findingSeverityMarkerValue(d.GetBody()); got != reviewFindingSeverityUnmatched {
			t.Errorf("no report, comment %d: marker %q", i, got)
		}
		if ownFindingNonBlocking(d.GetBody(), "") {
			t.Errorf("no report, comment %d reads as non-blocking:\n%s", i, d.GetBody())
		}
	}
	// A finding with no severity is unmatched too, not an empty marker.
	blank := []review.PerspectiveReport{{}}
	blank[0].Findings = []outputschema.Finding{{Title: "e", Summary: "s", File: "f.go", Line: 11}}
	drafts = draftReviewComments(comments[:1], nil)
	stampInlineCommentSeverity(drafts, comments[:1], blank)
	if got := findingSeverityMarkerValue(drafts[0].GetBody()); got != reviewFindingSeverityUnmatched {
		t.Errorf("blank severity: marker %q", got)
	}
	// A security-perspective finding is never non-blocking, even filed as
	// info and even beside a low finding from another perspective.
	sec := []review.PerspectiveReport{{}, {Perspective: review.PerspectiveSecurity}}
	sec[0].Findings = []outputschema.Finding{{Title: "f", Severity: outputschema.SeverityLow, Summary: "s", File: "f.go", Line: 11}}
	sec[1].Findings = []outputschema.Finding{{Title: "g", Severity: outputschema.SeverityInfo, Summary: "s", File: "f.go", Line: 11}}
	drafts = draftReviewComments(comments[:1], nil)
	stampInlineCommentSeverity(drafts, comments[:1], sec)
	if got := findingSeverityMarkerValue(drafts[0].GetBody()); got != reviewFindingSeveritySecurity {
		t.Errorf("security finding: marker %q, want %q", got, reviewFindingSeveritySecurity)
	}
	if ownFindingNonBlocking(drafts[0].GetBody(), "") {
		t.Errorf("security finding reads as non-blocking:\n%s", drafts[0].GetBody())
	}
}

// The relay marks each posted inline comment with its finding's severity.
func TestReviewRequestWatcher_InlineCommentsCarrySeverityMarker(t *testing.T) {
	s := &inlineReviewServer{}
	srv := s.start(t)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)
	isolateReviewRelayFiles(t)
	req := inlineReviewRequest()
	req.Report = verdictWithFindings(t, "changes_requested",
		outputschema.Finding{Title: "rename", Severity: outputschema.SeverityLow, Summary: "naming", File: "f.go", Line: 11, ReviewScope: "in-scope"})
	if _, err := WriteReviewRequest(dir, req); err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	if len(s.posts) != 1 || len(s.posts[0].Comments) != 1 {
		t.Fatalf("posts = %+v, want one review with one inline comment", s.posts)
	}
	body := s.posts[0].Comments[0].GetBody()
	if !strings.HasPrefix(body, "anchored finding") || findingSeverityMarkerValue(body) != "low" {
		t.Fatalf("inline comment body = %q, want the finding with a low severity marker", body)
	}
}

// fixedBlockingNoteAt is when the hive left the blocking notes in the
// fixed-blocking cases: an hour before the PR author's reply.
var fixedBlockingNoteAt = ownReplyAt.Add(-time.Hour)

// fixedBlockingPR is approvedPR(after) with the fixed-blocking rule on.
func fixedBlockingPR(after time.Duration) ownThreadsPR {
	pr := approvedPR(after)
	pr.resolveFixedBlocking = true
	return pr
}

// The fixed-blocking rule (hivecommons/hive#21663): with it on, the hive's
// own medium, high or critical finding is resolvable once its thread is
// outdated and the hive's approve of the PR's current head was asked for
// after the thread's last comment. Every other case, and every case with the
// rule off, classifies exactly as before.
func TestClassifyOwnReviewThread_FixedBlocking(t *testing.T) {
	c := testClient(t, "http://unused.invalid")
	c.SetAppBotLogin("hive[bot]")
	note := func(sev string) gqlComment {
		body := ownBodyUnlabelledFx
		if sev != "" {
			body = ownMarked("x may be nil here", sev)
		}
		return gqlComment{Author: "hive", AuthorType: "Bot", Body: body, CreatedAt: fixedBlockingNoteAt, Commit: "head0"}
	}
	medium := note("medium")
	addressed := authorReply("Addressed in 0bb2918.", 0)
	stranger := gqlComment{Author: "maintainer", AuthorType: "User", Body: "keep this open", CreatedAt: ownReplyAt.Add(time.Minute)}
	hiveAfter := func(body string) gqlComment {
		return gqlComment{Author: "hive", AuthorType: "Bot", Body: body, CreatedAt: ownReplyAt.Add(time.Hour)}
	}
	undated := medium
	undated.CreatedAt = time.Time{}
	truncated := func(th rawReviewThread, total int) rawReviewThread {
		th.Comments.TotalCount = total
		return th
	}
	off := approvedPR(10 * time.Minute)
	on := fixedBlockingPR(10 * time.Minute)
	for _, tc := range []struct {
		name    string
		thread  rawReviewThread
		blockAt string
		pr      ownThreadsPR
		want    ownThreadClass
	}{
		// On: the three blocking severities, answered by the author or not.
		{name: "on, medium, outdated, author replied, approved after", thread: typedRawThread("A", false, true, medium, addressed), pr: on, want: ownThreadFixedBlocking},
		{name: "on, medium, outdated, no reply, approved after the note", thread: typedRawThread("A", false, true, medium), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadFixedBlocking},
		{name: "on, high, outdated, approved after", thread: typedRawThread("A", false, true, note("high"), addressed), pr: on, want: ownThreadFixedBlocking},
		{name: "on, critical, outdated, approved after", thread: typedRawThread("A", false, true, note("CRITICAL"), addressed), pr: on, want: ownThreadFixedBlocking},
		{name: "on, the hive's own resolve reply after the approve", thread: typedRawThread("A", false, true, medium, addressed, hiveAfter(ownThreadsFixedBlockingReplyMarker)), pr: on, want: ownThreadFixedBlocking},
		// Off: exactly today's classes.
		{name: "off, medium, outdated, author replied, approved after", thread: typedRawThread("A", false, true, medium, addressed), pr: off, want: ownThreadAnswered},
		{name: "off, medium, outdated, no reply, approved after", thread: typedRawThread("A", false, true, medium), pr: approvedPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "off, high, outdated, zero pr", thread: typedRawThread("A", false, true, note("high")), want: ownThreadBlocking},
		// On, but a condition fails.
		{name: "on, not outdated", thread: typedRawThread("A", false, false, medium, addressed), pr: on, want: ownThreadAnswered},
		{name: "on, not outdated, no reply", thread: typedRawThread("A", false, false, medium), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "on, approved before the reply", thread: typedRawThread("A", false, true, medium, addressed), pr: fixedBlockingPR(-10 * time.Minute), want: ownThreadAnswered},
		{name: "on, approved at the reply's time", thread: typedRawThread("A", false, true, medium, addressed), pr: fixedBlockingPR(0), want: ownThreadAnswered},
		{name: "on, approved before the note", thread: typedRawThread("A", false, true, medium), pr: fixedBlockingPR(-2 * time.Hour), want: ownThreadBlocking},
		{name: "on, approve for an older head (head not confirmed)", thread: typedRawThread("A", false, true, medium, addressed), pr: ownThreadsPR{authorLogin: "author", authorType: "User", reviewAskedAt: ownReplyAt.Add(10 * time.Minute), resolveFixedBlocking: true}, want: ownThreadAnswered},
		{name: "on, approve carried with no time", thread: typedRawThread("A", false, true, medium, addressed), pr: ownThreadsPR{authorLogin: "author", authorType: "User", head: "head1", resolveFixedBlocking: true}, want: ownThreadAnswered},
		{name: "on, a third party replied", thread: typedRawThread("A", false, true, medium, stranger), pr: on, want: ownThreadAnswered},
		{name: "on, author then a third party", thread: typedRawThread("A", false, true, medium, addressed, stranger), pr: fixedBlockingPR(2 * time.Hour), want: ownThreadAnswered},
		{name: "on, the hive replied after the approve", thread: typedRawThread("A", false, true, medium, addressed, hiveAfter("one more thing")), pr: on, want: ownThreadAnswered},
		{name: "on, the note's time unknown", thread: typedRawThread("A", false, true, undated), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "on, more comments than read", thread: truncated(typedRawThread("A", false, true, medium, addressed), 3), pr: on, want: ownThreadAnswered},
		// On: never security, unmatched, unknown or unmarked.
		{name: "on, security", thread: typedRawThread("A", false, true, note(reviewFindingSeveritySecurity), addressed), pr: on, want: ownThreadAnswered},
		{name: "on, security, no reply", thread: typedRawThread("A", false, true, note(reviewFindingSeveritySecurity)), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "on, unmatched", thread: typedRawThread("A", false, true, note(reviewFindingSeverityUnmatched), addressed), pr: on, want: ownThreadAnswered},
		{name: "on, unmatched, no reply", thread: typedRawThread("A", false, true, note(reviewFindingSeverityUnmatched)), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "on, unknown marker", thread: typedRawThread("A", false, true, note("required"), addressed), pr: on, want: ownThreadAnswered},
		{name: "on, no marker", thread: typedRawThread("A", false, true, note(""), addressed), pr: on, want: ownThreadAnswered},
		{name: "on, no marker, no reply", thread: typedRawThread("A", false, true, note("")), pr: fixedBlockingPR(-30 * time.Minute), want: ownThreadBlocking},
		{name: "on, low at P3", thread: typedRawThread("A", false, true, note("low"), addressed), blockAt: "P3", pr: on, want: ownThreadAnswered},
		// On: a non-blocking note keeps its own rules.
		{name: "on, low, outdated, author replied", thread: typedRawThread("A", false, true, note("low"), addressed), pr: on, want: ownThreadAuthorAnswered},
		{name: "on, person's thread", thread: typedRawThread("A", false, true, gqlComment{Author: "maintainer", AuthorType: "User", Body: ownMarked("x", "medium"), CreatedAt: fixedBlockingNoteAt}), pr: on, want: ownThreadOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyOwnReviewThread(tc.thread, c.isOwnThreadAuthor, tc.blockAt, tc.pr); got != tc.want {
				t.Fatalf("class = %v, want %v", got, tc.want)
			}
		})
	}
}

// fixedBlockingThread is the hive's own outdated note marked sev, left on
// head0 at fixedBlockingNoteAt, on a PR by "author" whose head is now
// "head1", with replies.
func fixedBlockingThread(id, sev string, outdated bool, replies ...gqlComment) *gqlThread {
	th := ownAuthorPRThread(id, outdated, ownMarked("x may be nil here", sev), replies...)
	th.Comments[0].CreatedAt = fixedBlockingNoteAt
	return th
}

// fixedBlockingEvidence is the hive's approve of head1, asked for ten
// minutes after the author's reply, with the rule on or off.
func fixedBlockingEvidence(on bool) OwnThreadsEvidence {
	return OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(10 * time.Minute), ResolveFixedBlocking: on}
}

// The merge-refusal path with the rule on: the hive's own fixed medium
// finding is replied in once, naming the approved head, then resolved, and
// both writes are audited with the rule. Off, the same thread is left for a
// person exactly as before, with nothing written.
func TestResolveOwnReviewThreadsForMerge_FixedBlocking(t *testing.T) {
	addressed := authorReply("Addressed in 0bb2918.", 0)
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("rule on %v", on), func(t *testing.T) {
			api := &conversationRuleAPI{rules: rulesRequireThreadResolution}
			c, m, audits := readyThreadsClient(t, api, fixedBlockingThread("T-med", "medium", true, addressed))
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, fixedBlockingEvidence(on))
			if err != nil {
				t.Fatal(err)
			}
			if !on {
				if out.Resolved != 0 || out.OwnFixedBlocking != 0 || out.OwnAnswered != 1 || !out.NeedsPerson() || len(api.opList()) != 0 || len(*audits) != 0 {
					t.Fatalf("off: outcome = %+v writes=%v audits=%q, want the thread left for a person", out, api.opList(), *audits)
				}
				return
			}
			if !out.Cleared() || out.NeedsPerson() || out.Resolvable != 1 || out.Resolved != 1 || out.OwnFixedBlocking != 1 || out.OwnAuthorAnswered != 0 {
				t.Fatalf("on: outcome = %+v, want the fixed blocking note resolved and counted", out)
			}
			if got, want := api.opList(), []string{"reply:T-med", "resolve:T-med"}; !slices.Equal(got, want) {
				t.Fatalf("thread writes = %v, want %v", got, want)
			}
			if r := m.replies["T-med"]; len(r) != 1 || !strings.HasPrefix(r[0], ownThreadsFixedBlockingReply("head1")+"\n\n"+AttributionTrailerPrefix) || !strings.Contains(r[0], "`head1`") {
				t.Fatalf("replies = %q, want one reply naming head1", r)
			}
			if strings.ContainsAny(ownThreadsFixedBlockingReply("0123456789abcdef"), "@\u2013\u2014") {
				t.Fatalf("reply carries a mention or a dash: %q", ownThreadsFixedBlockingReply("0123456789abcdef"))
			}
			if !strings.Contains(ownThreadsFixedBlockingReply("0123456789abcdef"), "`0123456789ab`") {
				t.Fatalf("reply does not name the short head: %q", ownThreadsFixedBlockingReply("0123456789abcdef"))
			}
			if n := auditsWith(*audits, AuditActionPRReviewed, "state=thread_replied", "thread=T-med", "trigger=merge-refused-unresolved-conversations", "rule="+ownThreadsFixedBlockingRule); n != 1 {
				t.Fatalf("reply audits naming the rule = %d, want 1: %q", n, *audits)
			}
			if n := auditsWith(*audits, AuditActionPRReviewed, "state=thread_resolved", "thread=T-med", "trigger=merge-refused-unresolved-conversations", "rule="+ownThreadsFixedBlockingRule); n != 1 {
				t.Fatalf("resolve audits naming the rule = %d, want 1: %q", n, *audits)
			}
		})
	}
}

// With the rule on, what it does not admit stays as it was: nothing is
// resolved or replied, and a person is needed.
func TestResolveOwnReviewThreadsForMerge_FixedBlockingNotEnough(t *testing.T) {
	addressed := authorReply("Addressed in 0bb2918.", 0)
	stranger := gqlComment{Author: "maintainer", AuthorType: "User", Body: "keep this open", CreatedAt: ownReplyAt.Add(time.Minute)}
	approved := fixedBlockingEvidence(true)
	for _, tc := range []struct {
		name     string
		thread   *gqlThread
		evidence OwnThreadsEvidence
	}{
		{"not outdated", fixedBlockingThread("T-x", "medium", false, addressed), approved},
		{"approve for an older head", fixedBlockingThread("T-x", "medium", true, addressed), OwnThreadsEvidence{HeadSHA: "head0", HeadReviewAskedAt: approved.HeadReviewAskedAt, ResolveFixedBlocking: true}},
		{"approve carried with no time", fixedBlockingThread("T-x", "medium", true, addressed), OwnThreadsEvidence{HeadSHA: "head1", ResolveFixedBlocking: true}},
		{"review asked for before the last reply", fixedBlockingThread("T-x", "medium", true, addressed), OwnThreadsEvidence{HeadSHA: "head1", HeadReviewAskedAt: ownReplyAt.Add(-time.Minute), ResolveFixedBlocking: true}},
		{"a third party replied", fixedBlockingThread("T-x", "medium", true, stranger), approved},
		{"security", fixedBlockingThread("T-x", reviewFindingSeveritySecurity, true, addressed), approved},
		{"unmatched", fixedBlockingThread("T-x", reviewFindingSeverityUnmatched, true, addressed), approved},
		{"no marker", func() *gqlThread {
			th := fixedBlockingThread("T-x", "medium", true, addressed)
			th.Comments[0].Body = ownBodyUnlabelledFx
			return th
		}(), approved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &conversationRuleAPI{rules: rulesRequireThreadResolution}
			c, _, audits := readyThreadsClient(t, api, tc.thread)
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, tc.evidence)
			if err != nil {
				t.Fatal(err)
			}
			if out.Resolved != 0 || out.Cleared() || !out.NeedsPerson() || out.OwnFixedBlocking != 0 || out.Resolvable != 0 || len(api.opList()) != 0 || len(*audits) != 0 {
				t.Fatalf("outcome = %+v writes=%v audits=%q, want the thread left for a person", out, api.opList(), *audits)
			}
		})
	}
}

// With the rule on, a fixed blocking note counts for the "every unresolved
// thread" rule: beside two low notes all three are resolved in one pass, and
// only the blocking one is replied in and audited under the rule. Off, the
// blocking note keeps the two low notes open too.
func TestResolveOwnReviewThreadsForMerge_FixedBlockingBesideLowNotes(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("rule on %v", on), func(t *testing.T) {
			api := &conversationRuleAPI{rules: rulesRequireThreadResolution}
			c, m, audits := readyThreadsClient(t, api, fixedBlockingThread("T-med", "medium", true), ownLowThread("T-low1"), ownLowThread("T-low2"))
			out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, fixedBlockingEvidence(on))
			if err != nil {
				t.Fatal(err)
			}
			if !on {
				if out.Resolved != 0 || out.OwnBlocking != 1 || out.Skipped != "not-every-thread-resolvable" || len(api.opList()) != 0 {
					t.Fatalf("off: outcome = %+v writes=%v, want nothing resolved", out, api.opList())
				}
				return
			}
			if !out.Cleared() || out.Resolved != 3 || out.OwnFixedBlocking != 1 {
				t.Fatalf("on: outcome = %+v, want all three resolved", out)
			}
			got := append([]string(nil), m.resolved...)
			slices.Sort(got)
			if want := []string{"T-low1", "T-low2", "T-med"}; !slices.Equal(got, want) {
				t.Fatalf("resolved %v, want %v", got, want)
			}
			if len(m.replies) != 1 || len(m.replies["T-med"]) != 1 {
				t.Fatalf("replies = %v, want one, in T-med only", m.replies)
			}
			if n := auditsWith(*audits, "state=thread_resolved", "rule="+ownThreadsFixedBlockingRule); n != 1 {
				t.Fatalf("resolve audits naming the rule = %d, want 1: %q", n, *audits)
			}
			if n := auditsWith(*audits, "state=thread_resolved"); n != 3 {
				t.Fatalf("resolve audits = %d, want 3: %q", n, *audits)
			}
		})
	}
}

// A failed reply leaves the blocking note open: it is counted as failed and
// the PR is not cleared. A note that already carries the hive's reply (a
// retry) is resolved without a second one.
func TestResolveOwnReviewThreadsForMerge_FixedBlockingReply(t *testing.T) {
	api := &conversationRuleAPI{rules: rulesRequireThreadResolution, failReplies: true}
	c, m, audits := readyThreadsClient(t, api, fixedBlockingThread("T-med", "medium", true))
	out, err := c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, fixedBlockingEvidence(true))
	if err != nil {
		t.Fatal(err)
	}
	if out.Cleared() || out.Resolved != 0 || out.Failed != 1 || len(m.resolved) != 0 || len(*audits) != 0 {
		t.Fatalf("reply refused: outcome = %+v resolved=%v audits=%q, want the thread left open", out, m.resolved, *audits)
	}
	if got, want := api.opList(), []string{"reply:T-med"}; !slices.Equal(got, want) {
		t.Fatalf("thread writes = %v, want %v", got, want)
	}

	api = &conversationRuleAPI{rules: rulesRequireThreadResolution}
	replied := fixedBlockingThread("T-med", "medium", true, gqlComment{Author: "hive", AuthorType: "Bot", Body: ownThreadsFixedBlockingReply("head1"), CreatedAt: ownReplyAt.Add(time.Hour)})
	c, m, _ = readyThreadsClient(t, api, replied)
	out, err = c.ResolveOwnReviewThreadsForMerge(context.Background(), "o/r", 9, fixedBlockingEvidence(true))
	if err != nil || !out.Cleared() || !slices.Equal(m.resolved, []string{"T-med"}) {
		t.Fatalf("retry: outcome = %+v %v resolved=%v, want the thread resolved", out, err, m.resolved)
	}
	if got, want := api.opList(), []string{"resolve:T-med"}; !slices.Equal(got, want) {
		t.Fatalf("retry: thread writes = %v, want %v", got, want)
	}
}

// At a person's merge the rule applies with the same evidence: on, the fixed
// blocking note gets the fixed-blocking reply (not the 090 one), in quiet
// mode too, and is resolved with the ready-for-human-merge trigger; off, it
// is left for a person and nothing is written.
func TestResolveOwnReviewThreadsForHumanMerge_FixedBlocking(t *testing.T) {
	addressed := authorReply("Addressed in 0bb2918.", 0)
	for _, tc := range []struct {
		name  string
		on    bool
		reply bool
	}{
		{"on", true, true},
		{"on, quiet", true, false},
		{"off", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &conversationRuleAPI{rules: rulesRequireThreadResolution}
			c, m, audits := readyThreadsClient(t, api, fixedBlockingThread("T-med", "high", true, addressed), ownLowThread("T-low"))
			out, err := c.ResolveOwnReviewThreadsForHumanMerge(context.Background(), "o/r", 9, "main", tc.reply, fixedBlockingEvidence(tc.on))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.on {
				if out.Resolved != 0 || out.OwnAnswered != 1 || !out.NeedsPerson() || len(api.opList()) != 0 || len(*audits) != 0 {
					t.Fatalf("off: outcome = %+v writes=%v audits=%q, want nothing written", out, api.opList(), *audits)
				}
				return
			}
			if !out.Cleared() || out.Resolved != 2 || out.OwnFixedBlocking != 1 {
				t.Fatalf("outcome = %+v, want both resolved", out)
			}
			if r := m.replies["T-med"]; len(r) != 1 || !strings.HasPrefix(r[0], ownThreadsFixedBlockingReply("head1")) {
				t.Fatalf("replies in T-med = %q, want the fixed-blocking reply only", r)
			}
			wantLowReplies := 0
			if tc.reply {
				wantLowReplies = 1
			}
			if len(m.replies["T-low"]) != wantLowReplies {
				t.Fatalf("replies in T-low = %q, want %d", m.replies["T-low"], wantLowReplies)
			}
			if n := auditsWith(*audits, AuditActionPRReviewed, "state=thread_resolved", "thread=T-med", "trigger=ready-for-human-merge", "rule="+ownThreadsFixedBlockingRule); n != 1 {
				t.Fatalf("resolve audits naming the rule = %d, want 1: %q", n, *audits)
			}
		})
	}
}
