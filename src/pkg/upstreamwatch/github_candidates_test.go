package upstreamwatch

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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

// A file over the contents API's inline limit is read as a raw blob; read
// and decode failures are errors, and a path the API refuses is uncheckable.
func TestUpstreamFileBlobAndErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets/contents/big.go", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"type": "file", "encoding": "none", "sha": "blob1", "content": ""}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/git/blobs/blob1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "package big\n")
	})
	mux.HandleFunc("/repos/upstream/widgets/contents/bigbad.go", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"type": "file", "encoding": "none", "sha": "blob2", "content": ""}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/git/blobs/blob2", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
	})
	mux.HandleFunc("/repos/upstream/widgets/contents/odd.go", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"type": "file", "encoding": "rot13", "sha": "f2", "content": "x"}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/contents/boom.go", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
	})
	src := explicitSource(t, mux)
	ctx := context.Background()
	if content, found, err := src.UpstreamFile(ctx, "abc123", "big.go"); err != nil || !found || content != "package big\n" {
		t.Errorf("large file = %q %v %v, want the raw blob", content, found, err)
	}
	for path, want := range map[string]string{
		"bigbad.go": "read blob blob2 of upstream/widgets:bigbad.go",
		"odd.go":    "decode upstream/widgets:odd.go@abc123",
		"boom.go":   "read upstream/widgets:boom.go@abc123",
	} {
		if _, found, err := src.UpstreamFile(ctx, "abc123", path); err == nil || found || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: found %v err %v, want an error naming %q", path, found, err, want)
		}
	}
	if _, _, err := src.UpstreamFile(ctx, "abc123", "pkg/../a.go"); !errors.Is(err, errUncheckablePath) {
		t.Errorf("dot-dot path err = %v, want errUncheckablePath", err)
	}
}

// ForkPRFiles reads every page of a fork PR's files with their patches and
// rename sources, skipping entries with no filename.
func TestForkPRFilesPages(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/fork-org/fork-repo/pulls/12/files", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			writeJSON(w, `[{"filename": "pkg/new.go", "previous_filename": "pkg/old.go", "status": "renamed", "changes": 0, "sha": "s2"}]`)
			return
		}
		w.Header().Set("Link", `<http://`+r.Host+`/repos/fork-org/fork-repo/pulls/12/files?page=2>; rel="next"`)
		writeJSON(w, `[{"filename": "pkg/a.go", "status": "modified", "patch": "@@ -1 +1 @@\n-a\n+b", "changes": 2, "sha": "s1"}, {"filename": ""}, null]`)
	})
	files, err := explicitSource(t, mux).ForkPRFiles(context.Background(), 12)
	if err != nil {
		t.Fatalf("ForkPRFiles: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v, want two", files)
	}
	if f := files[0]; f.Path != "pkg/a.go" || f.Status != "modified" || f.Patch != "@@ -1 +1 @@\n-a\n+b" || f.Changes != 2 || f.SHA != "s1" {
		t.Errorf("first file = %+v", f)
	}
	if f := files[1]; f.Path != "pkg/new.go" || f.PreviousPath != "pkg/old.go" || f.Status != "renamed" {
		t.Errorf("renamed file = %+v", f)
	}
}

func TestForkPRFilesErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/fork-org/fork-repo/pulls/13/files", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
	})
	mux.HandleFunc("/repos/fork-org/fork-repo/pulls/14/files", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("Link", fmt.Sprintf(`<http://%s/repos/fork-org/fork-repo/pulls/14/files?page=%d>; rel="next"`, r.Host, page+2))
		writeJSON(w, `[{"filename": "a.go"}]`)
	})
	src := explicitSource(t, mux)
	if _, err := src.ForkPRFiles(context.Background(), 13); err == nil || !strings.Contains(err.Error(), "list files for fork-org/fork-repo#13") {
		t.Errorf("failed listing err = %v", err)
	}
	if _, err := src.ForkPRFiles(context.Background(), 14); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("endless listing err = %v, want the page bound", err)
	}
}

// UpstreamHead is the upstream default branch and the commit it points at.
func TestUpstreamHead(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"default_branch": "trunk"}`)
	})
	mux.HandleFunc("/repos/upstream/widgets/commits/trunk", func(w http.ResponseWriter, r *http.Request) {
		if accept := r.Header.Get("Accept"); !strings.Contains(accept, "sha") {
			t.Errorf("Accept = %q, want the SHA media type", accept)
		}
		_, _ = io.WriteString(w, "0123456789abcdef")
	})
	head, err := explicitSource(t, mux).UpstreamHead(context.Background())
	if err != nil || head.Branch != "trunk" || head.SHA != "0123456789abcdef" {
		t.Fatalf("head = %+v, %v; want trunk at 0123456789abcdef", head, err)
	}
}

func TestUpstreamHeadErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*http.ServeMux)
		want  string
	}{
		{"no upstream", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) })
		}, "not a fork"},
		{"no default branch", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"parent": {"full_name": "upstream/widgets"}}`)
			})
			mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) })
		}, "GitHub returned none"},
		{"head unreadable", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"parent": {"full_name": "upstream/widgets"}}`)
			})
			mux.HandleFunc("/repos/upstream/widgets", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"default_branch": "main"}`)
			})
			mux.HandleFunc("/repos/upstream/widgets/commits/main", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
			})
		}, "read head of upstream/widgets@main"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			tc.setup(mux)
			src := NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{})
			if _, err := src.UpstreamHead(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// ForkOriginPRs keeps the open or merged upstream PRs that come from the fork
// or name it, across pages, and reads the files of the ones from the fork.
func TestForkOriginPRs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/upstream/widgets/pulls", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != "all" || q.Get("sort") != "updated" || q.Get("direction") != "desc" {
			t.Errorf("query = %v, want all PRs, most recently updated first", q)
		}
		if q.Get("page") == "2" {
			writeJSON(w, `[{"number": 5, "state": "open", "title": "later", "head": {"repo": {"full_name": "fork-org/fork-repo"}}}]`)
			return
		}
		w.Header().Set("Link", `<http://`+r.Host+`/repos/upstream/widgets/pulls?page=2>; rel="next"`)
		writeJSON(w, `[
			{"number": 1, "state": "open", "title": "fix a", "head": {"repo": {"full_name": "Fork-Org/Fork-Repo"}}},
			{"number": 2, "state": "closed", "merged_at": "2026-08-01T00:00:00Z", "title": "port", "body": "Ports Fork-Org/fork-repo#9", "head": {"repo": {"full_name": "someone/else"}}},
			{"number": 3, "state": "closed", "title": "abandoned", "head": {"repo": {"full_name": "fork-org/fork-repo"}}},
			{"number": 4, "state": "open", "title": "unrelated", "head": {"repo": {"full_name": "other/repo"}}},
			null
		]`)
	})
	var fileReads []string
	mux.HandleFunc("/repos/upstream/widgets/pulls/", func(w http.ResponseWriter, r *http.Request) {
		fileReads = append(fileReads, r.URL.Path)
		if r.URL.Path == "/repos/upstream/widgets/pulls/1/files" {
			writeJSON(w, `[{"filename": "pkg/a.go", "status": "modified", "patch": "@@ -1 +1 @@\n-a\n+b"}]`)
			return
		}
		writeJSON(w, `[]`)
	})
	prs, err := explicitSource(t, mux).ForkOriginPRs(context.Background())
	if err != nil {
		t.Fatalf("ForkOriginPRs: %v", err)
	}
	if len(prs) != 3 || prs[0].Number != 1 || prs[1].Number != 2 || prs[2].Number != 5 {
		t.Fatalf("PRs = %+v, want #1, #2 and #5", prs)
	}
	if prs[0].Merged || len(prs[0].Files) != 1 || prs[0].Files[0].Path != "pkg/a.go" {
		t.Errorf("#1 = %+v, want open with its files", prs[0])
	}
	if !prs[1].Merged || prs[1].Files != nil || prs[1].Body != "Ports Fork-Org/fork-repo#9" {
		t.Errorf("#2 = %+v, want merged, matched by its body, files unread", prs[1])
	}
	want := "/repos/upstream/widgets/pulls/1/files|/repos/upstream/widgets/pulls/5/files"
	if got := strings.Join(fileReads, "|"); got != want {
		t.Errorf("file reads = %q, want %q", got, want)
	}
}

func TestForkOriginPRsErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*http.ServeMux)
		want  string
	}{
		{"no upstream", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{}`) })
		}, "not a fork"},
		{"list fails", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"parent": {"full_name": "upstream/widgets"}}`)
			})
			mux.HandleFunc("/repos/upstream/widgets/pulls", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
			})
		}, "list pull requests for upstream/widgets"},
		{"files fail", func(mux *http.ServeMux) {
			mux.HandleFunc("/repos/fork-org/fork-repo", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `{"parent": {"full_name": "upstream/widgets"}}`)
			})
			mux.HandleFunc("/repos/upstream/widgets/pulls", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, `[{"number": 7, "state": "open", "head": {"repo": {"full_name": "fork-org/fork-repo"}}}]`)
			})
			mux.HandleFunc("/repos/upstream/widgets/pulls/7/files", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message": "boom"}`, http.StatusInternalServerError)
			})
		}, "list files for upstream/widgets#7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			tc.setup(mux)
			src := NewGitHubSource(newTestClient(t, mux), "fork-org", "fork-repo", config.UpstreamWatchRepo{})
			if _, err := src.ForkOriginPRs(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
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
