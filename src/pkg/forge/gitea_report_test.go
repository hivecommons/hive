package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeForgejoReport is a fake Forgejo API holding one issue (#7) and its
// comments, enough to drive the report seam.
type fakeForgejoReport struct {
	mu             sync.Mutex
	state          string
	issuesDisabled bool
	comments       []gtComment
	nextID         int64
	creates        int
	edits          int
	commentGets    int
}

func (f *fakeForgejoReport) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const repo = "/api/v1/repos/acme/widgets"
		if f.issuesDisabled && strings.HasPrefix(r.URL.Path, repo+"/issues") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo:
			_, _ = fmt.Fprintf(w, `{"full_name":"acme/widgets","has_issues":%t}`, !f.issuesDisabled)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues/7":
			_, _ = fmt.Fprintf(w, `{"number":7,"state":%q}`, f.state)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues/8":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues/7/comments":
			f.commentGets++
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			start := (page - 1) * limit
			end := min(start+limit, len(f.comments))
			if start > len(f.comments) {
				start = end
			}
			b, _ := json.Marshal(f.comments[start:end])
			_, _ = w.Write(b)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues/7/comments":
			var in struct{ Body string }
			data, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(data, &in)
			f.nextID++
			f.comments = append(f.comments, gtComment{ID: f.nextID, Body: in.Body})
			f.creates++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, repo+"/issues/comments/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, repo+"/issues/comments/"), 10, 64)
			var in struct{ Body string }
			data, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(data, &in)
			for i := range f.comments {
				if f.comments[i].ID == id {
					f.comments[i].Body = in.Body
					f.edits++
					_, _ = w.Write([]byte(`{}`))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const reportMarker = "<!-- hive:advisory-digest -->"

func TestGiteaFamilyImplementsReportSeams(t *testing.T) {
	for _, kind := range []Kind{KindGitea, KindForgejo} {
		f, err := NewForge(kind, "t", Options{BaseURL: "https://git.example"})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if _, ok := f.(CommentUpserter); !ok {
			t.Errorf("%s adapter does not implement CommentUpserter", kind)
		}
		if _, ok := f.(IssueStateReader); !ok {
			t.Errorf("%s adapter does not implement IssueStateReader", kind)
		}
	}
}

func TestForgejoUpsertMarkedCommentCreatesThenEdits(t *testing.T) {
	fake := &fakeForgejoReport{state: "open"}
	// Unrelated comments come first and fill more than one page, so the
	// marked comment is found by paging.
	for i := 0; i < giteaPerPage+3; i++ {
		fake.nextID++
		fake.comments = append(fake.comments, gtComment{ID: fake.nextID, Body: "chatter"})
	}
	up := newTestForgejo(t, fake.server(t)).(CommentUpserter)
	ctx := context.Background()

	if err := up.UpsertMarkedComment(ctx, "widgets", 7, reportMarker, reportMarker+"\ncycle 1"); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if fake.creates != 1 || fake.edits != 0 {
		t.Fatalf("after first upsert creates=%d edits=%d, want 1 and 0", fake.creates, fake.edits)
	}
	if err := up.UpsertMarkedComment(ctx, "widgets", 7, reportMarker, reportMarker+"\ncycle 2"); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if fake.creates != 1 || fake.edits != 1 {
		t.Fatalf("after second upsert creates=%d edits=%d, want 1 and 1", fake.creates, fake.edits)
	}
	last := fake.comments[len(fake.comments)-1]
	if last.Body != reportMarker+"\ncycle 2" {
		t.Errorf("marked comment body = %q, want the second cycle", last.Body)
	}
}

func TestForgejoUpsertMarkedCommentScanIsBounded(t *testing.T) {
	fake := &fakeForgejoReport{state: "open"}
	for i := 0; i < giteaPerPage*(markedCommentScanMaxPages+2); i++ {
		fake.nextID++
		fake.comments = append(fake.comments, gtComment{ID: fake.nextID, Body: "chatter"})
	}
	up := newTestForgejo(t, fake.server(t)).(CommentUpserter)
	if err := up.UpsertMarkedComment(context.Background(), "widgets", 7, reportMarker, reportMarker); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if fake.commentGets != markedCommentScanMaxPages {
		t.Errorf("comment pages read = %d, want the cap %d", fake.commentGets, markedCommentScanMaxPages)
	}
	if fake.creates != 1 {
		t.Errorf("creates = %d, want 1 once the cap is hit", fake.creates)
	}
}

func TestForgejoUpsertMarkedCommentRefusesClosedReport(t *testing.T) {
	fake := &fakeForgejoReport{state: "closed"}
	up := newTestForgejo(t, fake.server(t)).(CommentUpserter)
	err := up.UpsertMarkedComment(context.Background(), "widgets", 7, reportMarker, reportMarker)
	if !errors.Is(err, ErrReportClosed) {
		t.Fatalf("err = %v, want ErrReportClosed", err)
	}
	if fake.creates != 0 || fake.edits != 0 {
		t.Errorf("a closed report was written to: creates=%d edits=%d", fake.creates, fake.edits)
	}
}

func TestForgejoUpsertMarkedCommentIssuesDisabled(t *testing.T) {
	fake := &fakeForgejoReport{state: "open", issuesDisabled: true}
	up := newTestForgejo(t, fake.server(t)).(CommentUpserter)
	err := up.UpsertMarkedComment(context.Background(), "widgets", 7, reportMarker, reportMarker)
	if !errors.Is(err, ErrIssuesDisabled) {
		t.Fatalf("err = %v, want ErrIssuesDisabled", err)
	}
}

func TestForgejoUpsertMarkedCommentRefusals(t *testing.T) {
	fake := &fakeForgejoReport{state: "open"}
	up := newTestForgejo(t, fake.server(t)).(CommentUpserter)
	ctx := context.Background()
	if err := up.UpsertMarkedComment(ctx, "widgets", 7, "", "body"); err == nil {
		t.Error("an empty marker was accepted")
	}
	if err := up.UpsertMarkedComment(ctx, "widgets", 7, reportMarker, "no marker"); err == nil {
		t.Error("a body without the marker was accepted; the next upsert could not find it")
	}
	if fake.creates != 0 {
		t.Errorf("creates = %d, want none", fake.creates)
	}
}

func TestForgejoIssueOpen(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		state string
		want  bool
	}{{"open", true}, {"closed", false}} {
		fake := &fakeForgejoReport{state: tc.state}
		r := newTestForgejo(t, fake.server(t)).(IssueStateReader)
		got, err := r.IssueOpen(ctx, "widgets", 7)
		if err != nil || got != tc.want {
			t.Errorf("state %s: IssueOpen = %v, %v; want %v", tc.state, got, err, tc.want)
		}
	}

	fake := &fakeForgejoReport{state: "open"}
	r := newTestForgejo(t, fake.server(t)).(IssueStateReader)
	if got, err := r.IssueOpen(ctx, "widgets", 8); err != nil || got {
		t.Errorf("missing issue: IssueOpen = %v, %v; want false, nil", got, err)
	}

	disabled := &fakeForgejoReport{state: "open", issuesDisabled: true}
	r = newTestForgejo(t, disabled.server(t)).(IssueStateReader)
	if _, err := r.IssueOpen(ctx, "widgets", 7); !errors.Is(err, ErrIssuesDisabled) {
		t.Errorf("issues disabled: err = %v, want ErrIssuesDisabled", err)
	}
}
