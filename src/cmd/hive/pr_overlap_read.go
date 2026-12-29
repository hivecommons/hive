package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// The merge train's hover names the files its members share
// (hivecommons/hive#27841). The lanes read those lists with a budget per pass
// and not at all with auto_merge.pr_overlap off, so a drawn member could stay
// unread for good. trainFilesReader reads such a member once per head, off
// the tracker build, and stores the list where the lanes store theirs.
const (
	trainFilesRetryAfter  = 5 * time.Minute
	trainFilesReadTimeout = 30 * time.Second
	trainFilesForgetAfter = time.Hour
	trainFilesPerPage     = 100
	trainFilesMaxPages    = 30 // GitHub lists at most 3000 files
	trainFilesCaller      = "hive:train_shared_files"

	trainFilesReading  = "its file list is being read now"
	trainFilesNoReader = "this hive has no GitHub access to read its files"
)

type trainFilesRead struct {
	running bool
	failed  string
	at      time.Time
}

type trainFilesReader struct {
	store *proverlap.Store
	read  func(ctx context.Context, repo string, number int, sha string) (proverlap.Head, error)
	now   func() time.Time

	mu    sync.Mutex
	reads map[string]trainFilesRead
	// one makes the reads take turns.
	one sync.Mutex
}

func newTrainFilesReader(store *proverlap.Store, read func(context.Context, string, int, string) (proverlap.Head, error)) *trainFilesReader {
	return &trainFilesReader{store: store, read: read, now: time.Now, reads: map[string]trainFilesRead{}}
}

// want starts a read of the head's file list unless one runs or failed within
// trainFilesRetryAfter, and says why the list is not there yet.
func (r *trainFilesReader) want(repo string, number int, sha string) string {
	if r == nil || r.read == nil {
		return trainFilesNoReader
	}
	key := strings.ToLower(repo) + "#" + strconv.Itoa(number) + "@" + sha
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.reads {
		if !e.running && now.Sub(e.at) >= trainFilesForgetAfter {
			delete(r.reads, k)
		}
	}
	last, seen := r.reads[key]
	if seen && (last.running || now.Sub(last.at) < trainFilesRetryAfter) {
		if last.failed != "" {
			return last.failed
		}
		return trainFilesReading
	}
	r.reads[key] = trainFilesRead{running: true, failed: last.failed, at: now}
	go r.run(key, repo, number, sha)
	if last.failed != "" {
		return last.failed
	}
	return trainFilesReading
}

func (r *trainFilesReader) run(key, repo string, number int, sha string) {
	r.one.Lock()
	defer r.one.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), trainFilesReadTimeout)
	defer cancel()
	head, err := r.read(ctx, repo, number, sha)
	done := trainFilesRead{at: r.now()}
	if err != nil {
		done.failed = trainFilesFailure(err)
	} else {
		r.store.Observe(head)
	}
	r.mu.Lock()
	r.reads[key] = done
	r.mu.Unlock()
}

// errTrainHeadMoved: the pull request has another head than the row drawn.
var errTrainHeadMoved = errors.New("a new commit was pushed; the next refresh reads it")

// trainFilesFailure words a failed read without the request it was for.
func trainFilesFailure(err error) string {
	var apiErr *gh.ErrorResponse
	var limited *gh.RateLimitError
	var abuse *gh.AbuseRateLimitError
	switch {
	case errors.Is(err, errTrainHeadMoved):
		return errTrainHeadMoved.Error()
	case errors.As(err, &limited), errors.As(err, &abuse):
		return "GitHub is limiting the hive's requests"
	case errors.As(err, &apiErr) && apiErr.Response != nil:
		return fmt.Sprintf("GitHub answered %d when the hive asked for its files", apiErr.Response.StatusCode)
	case errors.Is(err, context.DeadlineExceeded):
		return "GitHub did not answer in time"
	}
	return "the hive could not reach GitHub for its files"
}

// readTrainMemberFiles lists the files of repo's pull request at sha.
func readTrainMemberFiles(ctx context.Context, client *github.Client, repo string, number int, sha string) (proverlap.Head, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if client == nil || client.GoGitHub() == nil || !ok {
		return proverlap.Head{}, errors.New(trainFilesNoReader)
	}
	ctx = github.WithRESTCaller(ctx, trainFilesCaller)
	api := client.GoGitHub().PullRequests
	head := proverlap.Head{Repo: repo, Number: number, SHA: sha}
	opts := &gh.ListOptions{PerPage: trainFilesPerPage}
	for page := 1; ; page++ {
		list, resp, err := api.ListFiles(ctx, owner, name, number, opts)
		if err != nil {
			return proverlap.Head{}, err
		}
		for _, f := range list {
			if path := f.GetFilename(); path != "" {
				ranges, known := proverlap.PatchRanges(f.GetPatch())
				head.Files = append(head.Files, proverlap.FileChange{Path: path, Ranges: ranges, RangesKnown: known})
			}
			if old := f.GetPreviousFilename(); old != "" {
				head.Files = append(head.Files, proverlap.FileChange{Path: old})
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		if page == trainFilesMaxPages {
			head.Truncated = true
			break
		}
		opts.Page = resp.NextPage
	}
	// The list is the current head's: store it only for the head drawn.
	pr, _, err := api.Get(ctx, owner, name, number)
	if err != nil {
		return proverlap.Head{}, err
	}
	if pr.GetHead().GetSHA() != sha {
		return proverlap.Head{}, errTrainHeadMoved
	}
	head.Base = pr.GetBase().GetRef()
	return head, nil
}
