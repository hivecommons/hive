package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
)

func TestChangedFilesListerImplemented(t *testing.T) {
	for _, kind := range []Kind{KindGitea, KindForgejo, KindGitLab} {
		f, err := NewForge(kind, "t", Options{BaseURL: "https://git.example"})
		if err != nil {
			t.Fatalf("NewForge(%s): %v", kind, err)
		}
		if _, ok := f.(ChangedFilesLister); !ok {
			t.Errorf("%s forge does not implement ChangedFilesLister", kind)
		}
	}
}

// giteaFilesServer serves pulls/7/files: page 1 is a full page, page 2 holds
// a rename out of a protected path. The pull's head is sha "abc".
func giteaFilesServer(t *testing.T, failPage int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/acme/widgets/pulls/7/files":
			if got := r.URL.Query().Get("limit"); got != strconv.Itoa(giteaPerPage) {
				t.Errorf("limit = %q", got)
			}
			page := r.URL.Query().Get("page")
			if page == strconv.Itoa(failPage) {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var files []gtChangedFile
			switch page {
			case "1":
				for i := range giteaPerPage {
					files = append(files, gtChangedFile{Filename: fmt.Sprintf("src/f%02d.go", i)})
				}
			case "2":
				files = []gtChangedFile{
					{Filename: "docs/moved.md", PreviousFilename: ".github/workflows/ci.yml"},
					{Filename: "src/f00.go"},
				}
			default:
				files = []gtChangedFile{}
			}
			_ = json.NewEncoder(w).Encode(files)
		case "/api/v1/repos/acme/widgets/pulls/7":
			_, _ = w.Write([]byte(`{"number":7,"head":{"sha":"abc"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestGiteaChangedFilesPaginatesAndIncludesRenames(t *testing.T) {
	srv := giteaFilesServer(t, 0)
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "abc")
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	if len(got) != giteaPerPage+2 {
		t.Fatalf("got %d paths, want %d: %v", len(got), giteaPerPage+2, got)
	}
	tail := got[giteaPerPage:]
	if want := []string{".github/workflows/ci.yml", "docs/moved.md"}; !reflect.DeepEqual(tail, want) {
		t.Errorf("rename paths = %v, want %v", tail, want)
	}
}

func TestGiteaChangedFilesFailedPageReturnsError(t *testing.T) {
	srv := giteaFilesServer(t, 2)
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "")
	if err == nil || got != nil {
		t.Fatalf("ChangedFiles = %v, %v; want nil list and error", got, err)
	}
}

func TestGiteaChangedFilesTruncatedListingReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		files := make([]gtChangedFile, giteaPerPage)
		for i := range files {
			files[i] = gtChangedFile{Filename: r.URL.Query().Get("page") + "/" + strconv.Itoa(i)}
		}
		_ = json.NewEncoder(w).Encode(files)
	}))
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "")
	if err == nil || got != nil {
		t.Fatalf("ChangedFiles = %d paths, %v; want nil list and error", len(got), err)
	}
}

func TestGiteaChangedFilesHeadMismatchIsConflict(t *testing.T) {
	srv := giteaFilesServer(t, 0)
	defer srv.Close()
	f := newTestGitea(t, srv.URL, "acme")

	_, err := f.ChangedFiles(context.Background(), "widgets", 7, "def")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

// gitLabDiffsServer serves merge_requests/7/diffs over two pages linked by
// X-Next-Page; page 2 holds a rename. The merge request's head is sha "abc".
func gitLabDiffsServer(t *testing.T, failPage string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/acme%2Fwidgets/merge_requests/7/diffs":
			page := r.URL.Query().Get("page")
			if page == failPage {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var diffs []glMergeRequestDiff
			switch page {
			case "1":
				w.Header().Set("X-Next-Page", "2")
				diffs = []glMergeRequestDiff{{OldPath: "a.go", NewPath: "a.go"}}
			case "2":
				diffs = []glMergeRequestDiff{
					{OldPath: "protected/secret.yml", NewPath: "public/secret.yml"},
					{OldPath: "gone.go", NewPath: "gone.go"},
				}
			default:
				t.Errorf("unexpected page %q", page)
			}
			_ = json.NewEncoder(w).Encode(diffs)
		case "/api/v4/projects/acme%2Fwidgets/merge_requests/7":
			_, _ = w.Write([]byte(`{"iid":7,"sha":"abc"}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestGitLabChangedFilesPaginatesAndIncludesRenames(t *testing.T) {
	srv := gitLabDiffsServer(t, "")
	defer srv.Close()
	f := newTestGitLab(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "abc")
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	want := []string{"a.go", "protected/secret.yml", "public/secret.yml", "gone.go"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedFiles = %v, want %v", got, want)
	}
}

func TestGitLabChangedFilesFailedPageReturnsError(t *testing.T) {
	srv := gitLabDiffsServer(t, "2")
	defer srv.Close()
	f := newTestGitLab(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "")
	if err == nil || got != nil {
		t.Fatalf("ChangedFiles = %v, %v; want nil list and error", got, err)
	}
}

func TestGitLabChangedFilesTruncatedListingReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
		_ = json.NewEncoder(w).Encode([]glMergeRequestDiff{{OldPath: "p" + strconv.Itoa(page), NewPath: "p" + strconv.Itoa(page)}})
	}))
	defer srv.Close()
	f := newTestGitLab(t, srv.URL, "acme")

	got, err := f.ChangedFiles(context.Background(), "widgets", 7, "")
	if err == nil || got != nil {
		t.Fatalf("ChangedFiles = %d paths, %v; want nil list and error", len(got), err)
	}
}

func TestGitLabChangedFilesHeadMismatchIsConflict(t *testing.T) {
	srv := gitLabDiffsServer(t, "")
	defer srv.Close()
	f := newTestGitLab(t, srv.URL, "acme")

	_, err := f.ChangedFiles(context.Background(), "widgets", 7, "def")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}
