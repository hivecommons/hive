package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/evidence"
)

// stubReviewComplexity runs the measurement synchronously with a fixed
// result and a fresh cache, and counts the forge measurements.
func stubReviewComplexity(t *testing.T, d *evidence.ComplexityDelta, pr *gh.PullRequest) *int {
	t.Helper()
	calls := new(int)
	oldMeasure, oldGo := reviewComplexityMeasure, reviewComplexityGo
	reviewComplexityMeasure = func(_ *Client, _ string, _ int, _ string, _ bool) (*evidence.ComplexityDelta, *gh.PullRequest) {
		*calls++
		return d, pr
	}
	reviewComplexityGo = func(f func()) { f() }
	resetReviewComplexityCache()
	t.Cleanup(func() {
		reviewComplexityMeasure, reviewComplexityGo = oldMeasure, oldGo
		resetReviewComplexityCache()
	})
	return calls
}

func resetReviewComplexityCache() {
	reviewComplexityState.Lock()
	reviewComplexityState.done = map[string]*evidence.ComplexityDelta{}
	reviewComplexityState.running = map[string]bool{}
	reviewComplexityState.Unlock()
}

func TestReviewComplexityDeltaRecordsInBundleAndServesKicks(t *testing.T) {
	root := withEvidenceRoot(t)
	warnings := 1
	measured := &evidence.ComplexityDelta{
		Threshold: 15, Files: 2, BaseMaxCyclo: 9, HeadMaxCyclo: 17, MaxCycloDelta: 8, OverThresholdDelta: 1,
		WarningsDelta: &warnings, WarningsDeltaByTool: map[string]int{"go vet": 1},
		Crossed: []evidence.ComplexityFunction{{File: "pkg/a/a.go", Name: "Run", Cyclo: 17}},
	}
	pr := &gh.PullRequest{
		Number: gh.Ptr(7),
		User:   &gh.User{Login: gh.Ptr("hive-app[bot]"), Type: gh.Ptr("Bot")},
		Base:   &gh.PullRequestBranch{SHA: gh.Ptr("base1")},
		Head:   &gh.PullRequestBranch{SHA: gh.Ptr("h1")},
	}
	calls := stubReviewComplexity(t, measured, pr)
	c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, &ReviewEvidenceSettings{Enabled: true, Complexity: true})

	// The first kick never waits on the measurement.
	if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
		t.Fatalf("first call = %+v, want nil while the measurement runs", d)
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d, want 1", *calls)
	}
	b := mustLoadBundle(t, root, "h1")
	if b.ComplexityDelta == nil || b.ComplexityDelta.MaxCycloDelta != 8 || len(b.ComplexityDelta.Crossed) != 1 {
		t.Fatalf("bundle complexity_delta = %+v, want the measured delta", b.ComplexityDelta)
	}
	if err := (ReviewEvidenceVerifier{}).Verify(b); err != nil {
		t.Fatalf("bundle with complexity delta does not verify: %v", err)
	}

	// A later kick reads the cached delta.
	d := c.ReviewComplexityDelta("o/r", 7, "h1")
	if d == nil || d.HeadMaxCyclo != 17 || d.WarningsDelta == nil || *d.WarningsDelta != 1 || d.Crossed[0].Name != "Run" {
		t.Fatalf("cached delta = %+v, want the measured one", d)
	}

	// After a restart the bundle answers without measuring again.
	resetReviewComplexityCache()
	if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d == nil || d.OverThresholdDelta != 1 {
		t.Fatalf("delta from bundle = %+v, want the recorded one", d)
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d after restart, want still 1", *calls)
	}
}

func TestReviewComplexityDeltaOff(t *testing.T) {
	withEvidenceRoot(t)
	calls := stubReviewComplexity(t, &evidence.ComplexityDelta{Threshold: 15, Files: 1}, nil)
	for name, settings := range map[string]*ReviewEvidenceSettings{
		"not wired":      nil,
		"evidence off":   {Complexity: true},
		"complexity off": {Enabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, settings)
			if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
				t.Fatalf("delta = %+v, want nil", d)
			}
		})
	}
	if *calls != 0 {
		t.Fatalf("measurements = %d, want 0 when off", *calls)
	}
}

func TestReviewComplexityDeltaFailureNotRetried(t *testing.T) {
	root := withEvidenceRoot(t)
	calls := stubReviewComplexity(t, nil, nil)
	c := evidenceMergeClient(t, &evidenceMergeFixture{head: "h1"}, &ReviewEvidenceSettings{Enabled: true, Complexity: true})
	for i := 0; i < 3; i++ {
		if d := c.ReviewComplexityDelta("o/r", 7, "h1"); d != nil {
			t.Fatalf("delta = %+v, want nil after a failed measurement", d)
		}
	}
	if *calls != 1 {
		t.Fatalf("measurements = %d, want 1 (a failure is cached)", *calls)
	}
	if _, err := LoadReviewEvidence(ReviewEvidencePath(root, "o/r", 7, "h1")); err == nil {
		t.Fatal("a failed measurement started a bundle")
	}
}

// A renamed file is read at its old path on the base side, so an unchanged
// function over threshold is not reported as newly crossed; a 404 is an
// absent file, and any other read failure abandons the measurement.
func TestMeasureReviewComplexityRenameAndFetchErrors(t *testing.T) {
	src := "package a\n\nfunc F(x int) {\n" + strings.Repeat("\tif x > 0 {\n\t}\n", 20) + "}\n"
	for name, baseStatus := range map[string]int{"renamed": http.StatusOK, "absent": http.StatusNotFound, "server error": http.StatusBadGateway} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/pulls/"):
					fmt.Fprint(w, `{"number":7,"base":{"sha":"base1"}}`)
				case strings.Contains(r.URL.Path, "/compare/"):
					fmt.Fprint(w, `{"merge_base_commit":{"sha":"base1"},"files":[{"filename":"new.go","previous_filename":"old.go","status":"renamed"}]}`)
				default:
					base := r.URL.Query().Get("ref") == "base1"
					want := "/new.go"
					if base {
						want = "/old.go"
					}
					if !strings.HasSuffix(r.URL.Path, want) {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if base && baseStatus != http.StatusOK {
						w.WriteHeader(baseStatus)
						return
					}
					fmt.Fprintf(w, `{"type":"file","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(src)))
				}
			}))
			defer srv.Close()
			api := gh.NewClient(nil)
			api.BaseURL, _ = url.Parse(srv.URL + "/")
			c := &Client{client: api, logger: slog.New(slog.DiscardHandler)}

			d, _ := c.measureReviewComplexity("o/r", 7, "h1", false)
			switch baseStatus {
			case http.StatusOK:
				if d == nil || d.OverThresholdDelta != 0 || len(d.Crossed) != 0 {
					t.Fatalf("delta = %+v, want no change across a rename", d)
				}
			case http.StatusNotFound:
				if d == nil || d.OverThresholdDelta != 1 {
					t.Fatalf("delta = %+v, want the file counted as new", d)
				}
			default:
				if d != nil {
					t.Fatalf("delta = %+v, want nil on a failed read", d)
				}
			}
		})
	}
}

// With static analysis on, both trees are downloaded and a renamed file is
// still compared with its old path; a missing tree abandons the measurement.
func TestMeasureReviewComplexityStaticAnalysisTrees(t *testing.T) {
	// No analyzer binaries: only the tree handling is under test.
	t.Setenv("PATH", t.TempDir())
	src := "package a\n\nfunc F() {}\n"
	archive := func(name string) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(zw)
		_ = tw.WriteHeader(&tar.Header{Name: "o-r-sha/", Typeflag: tar.TypeDir, Mode: 0o755})
		_ = tw.WriteHeader(&tar.Header{Name: "o-r-sha/" + name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(src))})
		_, _ = tw.Write([]byte(src))
		_ = tw.Close()
		_ = zw.Close()
		return buf.Bytes()
	}
	for name, missing := range map[string]string{"both": "", "no base": "base1", "no head": "h1"} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/pulls/"):
					fmt.Fprint(w, `{"number":7,"base":{"sha":"base1"}}`)
				case strings.Contains(r.URL.Path, "/compare/"):
					fmt.Fprint(w, `{"merge_base_commit":{"sha":"base1"},"files":[{"filename":"new.go","previous_filename":"old.go"}]}`)
				case missing != "" && strings.HasSuffix(r.URL.Path, "/tarball/"+missing):
					w.WriteHeader(http.StatusNotFound)
				case strings.HasSuffix(r.URL.Path, "/tarball/base1"):
					_, _ = w.Write(archive("old.go"))
				default:
					_, _ = w.Write(archive("new.go"))
				}
			}))
			defer srv.Close()
			api := gh.NewClient(nil)
			api.BaseURL, _ = url.Parse(srv.URL + "/")
			c := &Client{client: api, logger: slog.New(slog.DiscardHandler)}

			d, _ := c.measureReviewComplexity("o/r", 7, "h1", true)
			if missing != "" {
				if d != nil {
					t.Fatalf("delta = %+v, want nil without both trees", d)
				}
				return
			}
			if d == nil || d.BaseMaxCyclo != 1 || d.HeadMaxCyclo != 1 {
				t.Fatalf("delta = %+v, want both sides measured", d)
			}
		})
	}
}
