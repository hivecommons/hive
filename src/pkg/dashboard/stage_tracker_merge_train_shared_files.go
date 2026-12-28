package dashboard

import (
	"strings"
)

// The files more than one pull request of a merge train changes, for the
// hover on the train's header (hivecommons/hive#27656). The page showed how
// many files a train's members share, never which. The list comes from the
// file lists the merge lanes already read for auto_merge.pr_overlap
// (TrainSharedFilesSource), restricted to the train's members, and rides on
// the base's merge_train_modes entry: at most mergeTrainOverlapFilesShown
// paths, so a base adds a few hundred bytes and at most about 3 KB.
const mergeTrainOverlapFilesShown = 30

// TrainSharedFilesSource is the optional second face of the head-overlap
// source cmd/hive installs. SharedFiles lists the paths that more than one
// of the pull requests in heads (number to head commit) changes, the most
// shared first; pending counts those whose file list is not read yet; ok is
// false when the comparison is switched off. Like HeadOverlapSource, it
// speaks the dashboard's own row types (StageTrackerSharedFile), so
// pkg/dashboard never imports the comparison (pkg/proverlap); cmd/hive's
// adapter converts.
type TrainSharedFilesSource interface {
	SharedFiles(repo string, heads map[int]string) (files []StageTrackerSharedFile, pending int, ok bool)
}

// StageTrackerSharedFile is one path that more than one pull request of the
// train changes, and the pull requests that change it, lowest number first.
// It is the dashboard's face of the comparison's answer; the JSON shape is
// the payload's documented `overlap.files` entry.
type StageTrackerSharedFile struct {
	Path string `json:"path"`
	PRs  []int  `json:"prs"`
}

// StageTrackerTrainOverlap is one train's shared files.
type StageTrackerTrainOverlap struct {
	// Members is how many pull requests of the train were compared, Pending
	// how many of them have no file list yet.
	Members int `json:"members"`
	Pending int `json:"pending,omitempty"`
	// Total counts every shared file; Files are the first of them.
	Total int                      `json:"total"`
	Files []StageTrackerSharedFile `json:"files"`
}

// mergeTrainOverlapOf caps the list and keeps the full count.
func mergeTrainOverlapOf(files []StageTrackerSharedFile, members, pending int) *StageTrackerTrainOverlap {
	o := &StageTrackerTrainOverlap{Members: members, Pending: pending, Total: len(files), Files: []StageTrackerSharedFile{}}
	if len(files) > mergeTrainOverlapFilesShown {
		files = files[:mergeTrainOverlapFilesShown]
	}
	o.Files = append(o.Files, files...)
	return o
}

// stageTrackerAttachTrainOverlap gives each mode the shared files of the
// pull requests in its base's line: the front and the waiting tickets the
// preparation pass confirmed against an open row. A base with no such line,
// or a hive with the comparison off, gets none.
func stageTrackerAttachTrainOverlap(modes []StageTrackerMergeTrainMode, queues []StageTrackerPreparationQueue, items []StageTrackerItem, src TrainSharedFilesSource, qualify func(string) string) {
	if src == nil {
		return
	}
	for i := range modes {
		m := &modes[i]
		for _, q := range queues {
			if !strings.EqualFold(q.Repo, m.Repo) || q.BaseRef != m.BaseRef || q.State != "observed" {
				continue
			}
			tickets := append([]StageTrackerPreparation(nil), q.Waiting...)
			if q.Owner != nil {
				tickets = append(tickets, *q.Owner)
			}
			heads := map[int]string{}
			for _, t := range tickets {
				if t.State == "inactive" {
					continue
				}
				for j := range items {
					it := &items[j]
					if it.Kind == "pr" && it.Number == t.Number && strings.EqualFold(it.Repo, q.Repo) && it.BaseRef == q.BaseRef && strings.TrimSpace(it.Head) != "" {
						heads[it.Number] = it.Head
						break
					}
				}
			}
			if len(heads) == 0 {
				break
			}
			repo := m.Repo
			if qualify != nil {
				repo = qualify(repo)
			}
			if files, pending, ok := src.SharedFiles(repo, heads); ok {
				m.Overlap = mergeTrainOverlapOf(files, len(heads), pending)
			}
			break
		}
	}
}

// trainSharedFilesSource is the installed head-overlap source when it can
// also list shared files, nil otherwise.
func (s *Server) trainSharedFilesSource() TrainSharedFilesSource {
	src, _ := s.headOverlapSourceRef().(TrainSharedFilesSource)
	return src
}
