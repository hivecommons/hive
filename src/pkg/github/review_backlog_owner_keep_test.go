package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// keptNoteSink is a closing sink that also keeps each lift note.
type keptNoteSink struct {
	fakeCloserSink
	liftNotes map[string]string
}

func (f *keptNoteSink) LiftBlock(ctx context.Context, repo string, ref ReviewBacklogRef, note string) error {
	if f.liftNotes == nil {
		f.liftNotes = map[string]string{}
	}
	f.liftNotes[ref.Key] = note
	return f.fakeCloserSink.LiftBlock(ctx, repo, ref, note)
}

// The owner's direction on Danathar/goodreads-mcp#540 (hivecommons/hive#23655).
const ownerKeepsBacklogOpen = "/hive decision ${1?}, ${_?} and ${@?} inside arithmetic still pass on main and on this head, so they are not fixed: leave #542 open for them."

type ownerKeepComment struct {
	login, body string
}

// ownerKeepServer serves o/r#5 merged at abc on base v5, its comments (404
// when comments is nil), write access for "owner" and read access for
// everyone else, and pkg/bridge.rs on the base still naming bridgeAndStage.
func ownerKeepServer(t *testing.T, comments []ownerKeepComment) *httptest.Server {
	t.Helper()
	// The process-wide 404 cache is keyed by host:port, and a closed server's
	// port is reused by a later one: a 404 another test cached for
	// /repos/o/r/pulls/5 on this port would be replayed here
	// (hivecommons/hive#21152, #23711).
	ResetREST404NegativeCacheForTest()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/o/r/pulls/5":
			_, _ = io.WriteString(w, `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
		case r.URL.Path == "/repos/o/r/issues/5/comments" && comments != nil:
			out := make([]map[string]any, 0, len(comments))
			for i, cm := range comments {
				out = append(out, map[string]any{
					"id": i + 1, "body": cm.body, "user": map[string]any{"login": cm.login, "type": "User"},
					"html_url": fmt.Sprintf("https://github.com/o/r/pull/5#issuecomment-%d", i+1),
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			perm := "read"
			if strings.Contains(r.URL.Path, "/owner/") {
				perm = "write"
			}
			_, _ = fmt.Fprintf(w, `{"permission":%q,"role_name":%q}`, perm, perm)
		case r.URL.Path == "/repos/o/r/contents/pkg/bridge.rs":
			body := "fn bridgeAndStage() {}\n"
			_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","name":"bridge.rs","path":"pkg/bridge.rs","content":%q}`, base64.StdEncoding.EncodeToString([]byte(body)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An item waits on o/r#5 and would close at its merge: reported fixed at the
// merged head, or (fileGone) with its file gone from the base. A person's
// recorded decision on the PR naming the item keeps it open; anything less
// does not.
func TestReviewBacklogOwnerDecisionKeepsItemOpenAtMerge(t *testing.T) {
	cases := []struct {
		name      string
		fileGone  bool
		comments  []ownerKeepComment
		wantKept  bool
		wantError bool
	}{
		{name: "reported fixed, owner decision names the item", comments: []ownerKeepComment{{"owner", ownerKeepsBacklogOpen}}, wantKept: true},
		{name: "file gone, owner decision names the item", fileGone: true, comments: []ownerKeepComment{{"owner", ownerKeepsBacklogOpen}}, wantKept: true},
		{name: "decision names the item by URL", comments: []ownerKeepComment{{"owner", "/hive decision https://github.com/o/r/issues/542 is not fixed by this"}}, wantKept: true},
		{name: "prose decision names the item", comments: []ownerKeepComment{{"owner", "Decision: keep o/r#542 open"}}, wantKept: true},
		{name: "decision from someone without write access", comments: []ownerKeepComment{{"drive-by", ownerKeepsBacklogOpen}}},
		{name: "decision from a bot", comments: []ownerKeepComment{{"hive[bot]", ownerKeepsBacklogOpen}}},
		{name: "decision names another item", comments: []ownerKeepComment{{"owner", "/hive decision leave #5420 and x/y#542 open"}}},
		{name: "plain comment, not a decision", comments: []ownerKeepComment{{"owner", "leave #542 open"}}},
		{name: "no comments", comments: []ownerKeepComment{}},
		{name: "comments unreadable", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withReviewBacklogState(t)
			srv := ownerKeepServer(t, tc.comments)
			sink := &keptNoteSink{fakeCloserSink: fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}}
			c := recheckClient(t, srv.URL, sink)
			rec := reviewBacklogFingerprintRecord{
				Destination: config.ReviewBacklogLinear, ItemID: "id-542", ItemKey: "#542", ItemNumber: 542,
				PRs: []int{5}, BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked,
				File: "pkg/bridge.rs", Title: "Review backlog (security): bridgeAndStage feeds special parameters into arithmetic",
				FixedAtHead: "abc", FixedNote: "`: HOME=1; (( $_ )); git log -1` is refused at head",
			}
			if tc.fileGone {
				rec.File, rec.FixedAtHead, rec.FixedNote = "pkg/gone.rs", "", ""
			}
			ledger := newReviewBacklogLedger()
			ledger.setFingerprint("o/r", "fp-542", rec)
			if err := ledger.save("", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}

			res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
			saved, err := loadReviewBacklog("")
			if err != nil {
				t.Fatal(err)
			}
			state := saved.Fingerprints["o/r"]["fp-542"].BlockState
			switch {
			case tc.wantError:
				if res.Errors != 1 || len(sink.closed) != 0 || len(sink.lifted) != 0 || state != reviewBacklogBlockBlocked {
					t.Fatalf("result = %+v closed=%v lifted=%v state=%q, want nothing closed or lifted and the item still blocked", res, sink.closed, sink.lifted, state)
				}
			case tc.wantKept:
				if res.Closed != 0 || res.Lifted != 1 || len(sink.closed) != 0 || state != reviewBacklogBlockLifted {
					t.Fatalf("result = %+v closed=%v state=%q, want the item lifted and left open", res, sink.closed, state)
				}
				note := sink.liftNotes["#542"]
				for _, want := range []string{"Unblocked, not closed: o/r#5 merged", "@owner's recorded decision on [o/r#5](https://github.com/o/r/pull/5#issuecomment-1)", "close this item by hand"} {
					if !strings.Contains(note, want) {
						t.Errorf("lift note lacks %q:\n%s", want, note)
					}
				}
				if fixed := strings.Contains(note, "its review at abc reported this finding fixed"); fixed == tc.fileGone {
					t.Errorf("lift note mentions the fixed report = %v, want %v:\n%s", fixed, !tc.fileGone, note)
				}
			default:
				if res.Closed != 1 || strings.Join(sink.closed, ",") != "#542" || state != reviewBacklogBlockClosed {
					t.Fatalf("result = %+v closed=%v state=%q, want the item closed as before", res, sink.closed, state)
				}
			}
		})
	}
}

func TestReviewBacklogItemRefPattern(t *testing.T) {
	issue := reviewBacklogFingerprintRecord{ItemNumber: 542, ItemKey: "#542", ItemURL: "https://github.com/o/r/issues/542"}
	linear := reviewBacklogFingerprintRecord{ItemKey: "ENG-12", ItemURL: "https://linear.app/t/issue/ENG-12"}
	cases := []struct {
		rec  reviewBacklogFingerprintRecord
		text string
		want bool
	}{
		{issue, "leave #542 open", true},
		{issue, "Refers to (#542).", true},
		{issue, "#542", true},
		{issue, "keep O/R#542 open", true},
		{issue, "see https://github.com/o/r/issues/542#issuecomment-1", true},
		{issue, "#5420 is fixed", false},
		{issue, "x/y#542 is fixed", false},
		{issue, "o/r#5421", false},
		{issue, "issue 542", false},
		{linear, "ENG-12 stays open", true},
		{linear, "eng-12", true},
		{linear, "ENG-123 is done", false},
		{linear, "XENG-12", false},
	}
	for _, tc := range cases {
		if got := reviewBacklogItemRefPattern("o/r", tc.rec).MatchString(tc.text); got != tc.want {
			t.Errorf("%s matches %q = %v, want %v", tc.rec.ItemKey, tc.text, got, tc.want)
		}
	}
	if reviewBacklogItemRefPattern("o/r", reviewBacklogFingerprintRecord{}) != nil {
		t.Error("an item with no number, key or URL has a pattern")
	}
}
