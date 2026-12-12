package upstreamwatch

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const mergedSearchPage = `{"total_count": 3, "incomplete_results": false, "items": [
	{"number": 9, "title": "🐛 fix: b", "html_url": "https://github.com/fork-org/fork-repo/pull/9", "user": {"login": "hive-bot"},
	 "labels": [{"name": "author/hive"}], "pull_request": {"merged_at": "2026-08-20T05:00:00Z"}},
	{"number": 7, "title": "fix: a", "user": {"login": "alice"}, "pull_request": {"merged_at": "2026-08-20T02:00:00Z"}},
	{"number": 8, "title": "an issue, not a PR"}
]}`

// The merged-PR search narrows a window holding more PRs than one search
// returns, and lists the PRs oldest merge first.
func TestMergedForkPRsNarrowsAndSorts(t *testing.T) {
	var queries []string
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("q"))
		if len(queries) == 1 {
			writeJSON(w, `{"total_count": 1500, "incomplete_results": false, "items": []}`)
			return
		}
		writeJSON(w, mergedSearchPage)
	})
	since := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	listing, err := explicitSource(t, mux).MergedForkPRs(context.Background(), since)
	if err != nil {
		t.Fatalf("MergedForkPRs: %v", err)
	}
	prefix := "repo:fork-org/fork-repo is:pr is:merged merged:" + since.Format(searchTimeLayout) + ".."
	if len(queries) != 2 || !strings.HasPrefix(queries[0], prefix) || !strings.HasPrefix(queries[1], prefix) || queries[0] == queries[1] {
		t.Fatalf("queries = %q, want a narrowed second search from %s", queries, since)
	}
	if len(listing.PRs) != 2 || listing.PRs[0].Number != 7 || listing.PRs[1].Number != 9 {
		t.Fatalf("PRs = %+v, want #7 then #9 and no plain issue", listing.PRs)
	}
	if pr := listing.PRs[1]; pr.Author != "hive-bot" || len(pr.Labels) != 1 || pr.Labels[0] != "author/hive" ||
		!pr.MergedAt.Equal(time.Date(2026, 8, 20, 5, 0, 0, 0, time.UTC)) {
		t.Errorf("PR #9 = %+v", pr)
	}
	if !listing.Through.After(since) || !listing.Through.Before(time.Now().Add(-7*24*time.Hour)) {
		t.Errorf("through = %v, want the narrowed window's end", listing.Through)
	}
}

func TestMergedForkPRsTruncatedWhenWindowCannotNarrow(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"total_count": 5000, "incomplete_results": false, "items": []}`)
	})
	_, err := explicitSource(t, mux).MergedForkPRs(context.Background(), time.Now().Add(-time.Hour))
	var trunc *TruncatedError
	if !errors.As(err, &trunc) || trunc.Kind != KindPR {
		t.Fatalf("err = %v, want a PR TruncatedError", err)
	}
}

func TestMergedForkPRsRejectsIncompleteResults(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"total_count": 1, "incomplete_results": true, "items": []}`)
	})
	if _, err := explicitSource(t, mux).MergedForkPRs(context.Background(), time.Now().Add(-48*time.Hour)); err == nil ||
		!strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("err = %v, want incomplete results refused", err)
	}
}

func TestUpstreamFileReadsAtCommit(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets/contents/pkg/a.go", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.URL.Query().Get("ref"); ref != "abc123" {
			t.Errorf("ref = %q, want the checked commit", ref)
		}
		writeJSON(w, `{"type": "file", "encoding": "base64", "sha": "f1", "content": "`+base64.StdEncoding.EncodeToString([]byte("package a\n"))+`"}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/contents/pkg/gone.go", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message": "Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("/repos/upstream/widgets/contents/pkg", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `[{"type": "file", "name": "a.go", "path": "pkg/a.go"}]`)
	})
	src := explicitSource(t, mux)
	ctx := context.Background()
	if content, found, err := src.UpstreamFile(ctx, "abc123", "pkg/a.go"); err != nil || !found || content != "package a\n" {
		t.Errorf("file = %q %v %v, want its content", content, found, err)
	}
	if _, found, err := src.UpstreamFile(ctx, "abc123", "pkg/gone.go"); err != nil || found {
		t.Errorf("missing file = %v %v, want absent without error", found, err)
	}
	if _, found, err := src.UpstreamFile(ctx, "abc123", "pkg"); err != nil || !found {
		t.Errorf("directory = %v %v, want present", found, err)
	}
}

// The labeler writes to the fork's PRs only, and a label already gone is
// not an error.
func TestGitHubCandidateLabeler(t *testing.T) {
	var writes []string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/fork-org/fork-repo/issues/5/labels", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		writes = append(writes, r.Method+" labels "+strings.TrimSpace(string(body)))
		writeJSON(w, `[{"name": "upstream-candidate"}]`)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo/issues/5/labels/upstream-candidate", func(w http.ResponseWriter, r *http.Request) {
		writes = append(writes, r.Method+" label")
		http.Error(w, `{"message": "Label does not exist"}`, http.StatusNotFound)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo/issues/5/comments", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		writes = append(writes, r.Method+" comment "+strings.TrimSpace(string(body)))
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, `{"id": 1}`)
	})
	l := NewGitHubCandidateLabeler(newTestClient(t, mux), "fork-org", "fork-repo")
	ctx := context.Background()
	if err := l.AddLabel(ctx, 5, "upstream-candidate"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	if err := l.RemoveLabel(ctx, 5, "upstream-candidate"); err != nil {
		t.Fatalf("RemoveLabel of a missing label: %v", err)
	}
	if err := l.Comment(ctx, 5, "note"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	want := []string{`POST labels ["upstream-candidate"]`, "DELETE label", `POST comment {"body":"note"}`}
	if strings.Join(writes, "|") != strings.Join(want, "|") {
		t.Errorf("writes = %q, want %q", writes, want)
	}
}
