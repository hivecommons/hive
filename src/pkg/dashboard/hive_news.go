package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/hivenews"
)

// Hive News wiring (hivecommons/hive#28901, slice 1). The feature itself —
// the edition builder, the on-disk store and the daily publisher — lives
// in the hivenews subpackage; this file is only the extractor that hands
// the Server's own records to it, plus the route registrations. It adds no
// field and no method to Server (see shape_admission_test.go): everything
// here is a free function over the state the Server already exposes.

// hiveNewsDir is where published editions persist: hive-news/YYYY/MM/DD.json
// under the hive's data volume. Empty when there is no data volume, which
// keeps every edition in memory only.
var hiveNewsDir = "/data/hive-news"

// hiveNewsStoreDir returns the directory to keep editions in, or "" when
// the data volume is absent (the same test the merged ledger uses).
func hiveNewsStoreDir() string {
	if _, err := os.Stat(filepath.Dir(hiveNewsDir)); err != nil {
		return ""
	}
	return hiveNewsDir
}

// hiveNewsSources adapts the Server's own records onto hivenews.Sources.
// No code-host call is made anywhere in Hive News: what was merged comes
// from the merge record on the data volume, what is open from the activity
// monitor's memoised list, and the repository list from the status
// snapshot — so the newspaper works the same on every forge the hive
// supports.
func hiveNewsSources(s *Server) hivenews.Sources {
	return hivenews.Sources{
		MergedSince: func(since, now time.Time) []hivenews.MergedEntry {
			entries := s.mergedLedger().Since(since, now)
			out := make([]hivenews.MergedEntry, 0, len(entries))
			for _, e := range entries {
				out = append(out, hivenews.MergedEntry{Repo: e.Repo, Number: e.Number, Title: e.Title, URL: e.URL, MergedAt: e.MergedAt})
			}
			return out
		},
		OpenItems: func() ([]hivenews.OpenItem, bool) {
			// Read the memoised /api/stage-tracker payload the same way
			// the hub activity digest does (hub_activity.go): never the
			// synchronous builder, never a tracker client.
			s.statusMu.RLock()
			status := s.status
			s.statusMu.RUnlock()
			if status == nil {
				return nil, false
			}
			body, _, _, _ := s.stageTrackerPayloadFrom(context.Background(), status, time.Now().UTC(), false, true)
			if body == nil {
				return nil, false
			}
			var tracker struct {
				Items []StageTrackerItem `json:"items"`
			}
			if json.Unmarshal(body, &tracker) != nil {
				return nil, false
			}
			out := make([]hivenews.OpenItem, 0, len(tracker.Items))
			for _, it := range tracker.Items {
				item := hivenews.OpenItem{
					Repo:   it.Repo,
					Number: it.Number,
					Kind:   it.Kind,
					Title:  it.Title,
					URL:    it.URL,
					Labels: it.Labels,
				}
				if it.CreatedAt != nil {
					item.CreatedAt = *it.CreatedAt
				}
				out = append(out, item)
			}
			return out, true
		},
		Repos: func() []hivenews.Repo {
			s.statusMu.RLock()
			status := s.status
			s.statusMu.RUnlock()
			if status == nil {
				return nil
			}
			// Private stays private: the same public set the Battle Log
			// and the "report this row" form trust (publicRepos(), #28805).
			pub := s.publicRepos()
			out := make([]hivenews.Repo, 0, len(status.Repos))
			for _, r := range status.Repos {
				name := overviewRepoName(r)
				if name == "" {
					continue
				}
				out = append(out, hivenews.Repo{Name: name, Private: !pub.allows(name)})
			}
			return out
		},
		IsPublic: func(repo string) bool {
			return s.publicRepos().allows(repo)
		},
		Now: mergedLedgerNow,
	}
}

// registerHiveNewsRoutes wires the Hive News API onto the dashboard's mux:
// today's live front page, one day's published edition, and the archive
// list. Called from RegisterAPI, so the routes sit behind the same
// authentication as every other dashboard read.
func registerHiveNewsRoutes(s *Server) {
	news := hivenews.New(hiveNewsSources(s), hivenews.NewStore(hiveNewsStoreDir()))
	news.SetLogger(s.logger)
	s.mux.HandleFunc("GET /api/hive-news", news.HandleToday)
	s.mux.HandleFunc("GET /api/hive-news/archive", news.HandleArchive)
	s.mux.HandleFunc("GET /api/hive-news/edition/{date}", news.HandleEdition)
}

// startHiveNewsPublisher runs the daily edition schedule until ctx ends.
// It builds its own service over the same sources and store: the handler
// service and the publisher share nothing in memory, only the immutable
// files on the data volume.
//
// A server whose dependencies were never wired (RegisterAPI not called —
// a bare Start() in a test) publishes nothing, so a test boot can never
// write editions onto a live host's data volume.
func startHiveNewsPublisher(s *Server, ctx context.Context) {
	if s == nil || s.deps == nil {
		return
	}
	news := hivenews.New(hiveNewsSources(s), hivenews.NewStore(hiveNewsStoreDir()))
	news.SetLogger(s.logger)
	news.StartPublisher(ctx)
}
