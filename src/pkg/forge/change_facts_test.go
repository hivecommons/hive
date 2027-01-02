package forge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/github"
)

// changeServer answers the reads behind one pull request, o/r#7 at head h1.
// Every check is listed, advisory ones too, a red queue policy counts as
// waiting while needs-human is on, and a part GitHub fails is marked unread.
func changeServer(t *testing.T, labels []string, broken string) ChangeFactsReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		if broken != "" && strings.HasSuffix(path, broken) {
			http.Error(w, `{"message":"down"}`, http.StatusUnprocessableEntity)
			return
		}
		var body any
		switch {
		case strings.HasSuffix(path, "/pulls/7"):
			ls := []map[string]string{}
			for _, l := range labels {
				ls = append(ls, map[string]string{"name": l})
			}
			body = map[string]any{"number": 7, "state": "open", "title": "fix", "commits": 1, "changed_files": 1, "labels": ls,
				"user": map[string]any{"login": "sam"}, "head": map[string]any{"sha": "h1"}, "body": "text",
				"base": map[string]any{"ref": "main"}}
		case strings.HasSuffix(path, "/status"):
			body = map[string]any{"statuses": []map[string]any{{"context": "tide", "state": "pending"}, {"context": "build", "state": "error"}}}
		case strings.HasSuffix(path, "/check-runs"):
			run := func(id int, name, status, conclusion string) map[string]any {
				return map[string]any{"id": id, "name": name, "status": status, "conclusion": conclusion}
			}
			runs := []map[string]any{run(1, "test", "completed", "success"), run(2, "Playwright", "completed", "cancelled"),
				run(3, "docs", "completed", "skipped"), run(4, "shard", "in_progress", ""), run(5, "odd", "completed", "new_word"),
				run(6, "native-queue-policy", "completed", "failure")}
			body = map[string]any{"total_count": len(runs), "check_runs": runs}
		case strings.HasSuffix(path, "/commits"):
			body = []map[string]any{{"sha": "h1", "commit": map[string]any{"message": "fix it"}}}
		case strings.HasSuffix(path, "/files"):
			body = []map[string]any{{"filename": "b.go", "previous_filename": ".gitlab-ci.yml", "status": "renamed"}}
		case strings.HasSuffix(path, "/protection/required_status_checks"):
			// The target branch main requires "test" and "e2e"; only "test"
			// has a check run on the head.
			body = map[string]any{"contexts": []string{"test", "e2e"}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return NewGitHubChangeFactsReader(github.NewClient("t", "o", []string{"r"}, slog.Default(), srv.URL))
}

func TestGitHubChangeFactsListsEveryCheck(t *testing.T) {
	got, err := changeServer(t, []string{"needs-human"}, "").ReadChangeFacts(context.Background(), "o/r", "7")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Open || got.Head != "h1" || got.Author != "sam" || !got.ChecksRead || !got.CommitsRead || !got.PathsRead {
		t.Fatalf("facts = %+v", got)
	}
	want := map[string]adjudication.CheckState{"tide": "running", "build": "failed", "test": "passed", "Playwright": "cancelled",
		"docs": "passed", "shard": "running", "odd": "failed", "native-queue-policy": "running"}
	for _, c := range got.Checks {
		if want[c.Name] != c.State {
			t.Errorf("%s = %s, want %s", c.Name, c.State, want[c.Name])
		}
		if queue := c.Name == "tide" || c.Name == "native-queue-policy"; c.Queue != queue {
			t.Errorf("%s queue = %v", c.Name, c.Queue)
		}
		delete(want, c.Name)
	}
	if len(want) != 0 {
		t.Errorf("checks left out: %v", want)
	}
	if strings.Join(got.Paths, " ") != "b.go .gitlab-ci.yml" {
		t.Errorf("paths = %v, want both names of the renamed file", got.Paths)
	}
}

// Without the label the queue policy's red has another reason, so it counts.
func TestGitHubChangeFactsQueuePolicyRed(t *testing.T) {
	got, err := changeServer(t, nil, "").ReadChangeFacts(context.Background(), "o/r", "7")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got.Checks {
		if c.Name == "native-queue-policy" && c.State != adjudication.CheckFailed {
			t.Fatalf("queue policy = %s, want failed", c.State)
		}
	}
}

func TestGitHubChangeFactsMarksUnreadParts(t *testing.T) {
	for broken, read := range map[string]func(ChangeFacts) bool{
		"/check-runs": func(f ChangeFacts) bool { return f.ChecksRead },
		"/commits":    func(f ChangeFacts) bool { return f.CommitsRead },
		"/files":      func(f ChangeFacts) bool { return f.PathsRead },
	} {
		got, err := changeServer(t, nil, broken).ReadChangeFacts(context.Background(), "o/r", "7")
		if err != nil || read(got) {
			t.Errorf("%s failed: facts = %+v, err = %v, want that part unread", broken, got, err)
		}
	}
	if _, err := changeServer(t, nil, "").ReadChangeFacts(context.Background(), "o/r", "!7"); err == nil {
		t.Error("an id that is not a number was read")
	}
}

// The branch requires "test" and "e2e"; only "test" reported on the head, so
// the reader names "e2e" as required and not reported.
func TestGitHubChangeFactsNamesRequiredNotReported(t *testing.T) {
	got, err := changeServer(t, nil, "").ReadChangeFacts(context.Background(), "o/r", "7")
	if err != nil {
		t.Fatal(err)
	}
	if !got.RequiredRead || strings.Join(got.RequiredNotReported, ",") != "e2e" {
		t.Fatalf("required read = %v, not reported = %v, want e2e", got.RequiredRead, got.RequiredNotReported)
	}
}

// A branch whose required-check list cannot be read is unread, not empty.
func TestGitHubChangeFactsRequiredListUnread(t *testing.T) {
	got, err := changeServer(t, nil, "/protection/required_status_checks").ReadChangeFacts(context.Background(), "o/r", "7")
	if err != nil {
		t.Fatal(err)
	}
	if got.RequiredRead || got.RequiredNotReported != nil {
		t.Fatalf("required read = %v, not reported = %v, want the list unread", got.RequiredRead, got.RequiredNotReported)
	}
}

// The seam is optional: without a client it is absent, not broken.
func TestGitHubChangeFactsReaderWithoutClient(t *testing.T) {
	if got := NewGitHubChangeFactsReader(nil); got != nil {
		t.Fatalf("reader without a client = %v, want nil", got)
	}
}
