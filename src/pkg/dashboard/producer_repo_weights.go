package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/repoweight"
)

// How producers are spread over the repositories (hivecommons/hive#28991).
// pkg/repoweight owns the rule. This file only hands it what the hive already
// holds: the board, the merge record, the flow history and Buzzsaw's last
// answer. Nothing here calls a forge.

const (
	// producerOpenedWindow is the Flow panel's Producing window.
	producerOpenedWindow = time.Hour
	// producerTurnPasses is how many passes a turn is given a repository for;
	// a worker uses as many as it runs.
	producerTurnPasses = 8
	// producerTurnMaxRepos bounds the list a caller may send.
	producerTurnMaxRepos = 500
	// buzzsawMinReviews is how many reviews a median needs. Buzzsaw applies
	// the same minimum to change_ci itself.
	buzzsawMinReviews  = 5
	buzzsawStageRecord = "Buzzsaw"
)

// producerRepoWeights weighs every managed repository from the hive's records.
func (s *Server) producerRepoWeights(now time.Time) repoweight.Answer {
	cfg, status := s.laneConfig(), s.chatStatusSnapshot()
	if cfg == nil {
		return repoweight.Compute(repoweight.Board{Now: now, MergeWindow: producerOpenedWindow, OpenedWindow: producerOpenedWindow}, repoweight.Settings{})
	}
	setting := cfg.Governor.ProducerRepoWeighting
	b := repoweight.Board{Now: now, MergeWindow: setting.Window(), OpenedWindow: producerOpenedWindow}
	if status != nil {
		b.AsOf = status.Timestamp
		merged := map[string]int{}
		for _, e := range s.mergedLedger().Since(now.Add(-b.MergeWindow), now) {
			merged[strings.ToLower(e.Repo)]++
		}
		opened := s.flowHistory().OpenedByRepo(now.Add(-b.OpenedWindow), now)
		if setting.Enabled {
			s.buzzsaw.snapshot() // keeps the reading fresh, at most once per refresh interval
		}
		stages := readBuzzsawStages(s.buzzsaw.last())
		qualify := s.mergedRepoQualifier()
		for _, repo := range status.Repos {
			name := qualify(overviewRepoName(repo))
			key := strings.ToLower(name)
			in := repoweight.Input{
				Repo: name, Paused: repo.Paused, Unread: repo.CountsIncomplete || repo.IssuesSyncing,
				OpenIssues: repo.Issues, WorkableIssues: len(repo.ActionableIssues), InFlight: len(repo.ActionableIssues) + len(repo.OpenPrs),
				Merged: merged[key], IssuesOpened: opened[key],
			}
			for _, pr := range frontendRepoPRs(repo, false) {
				if !pr.pr.CreatedAt.IsZero() {
					in.ChangesOpenedAt = append(in.ChangesOpenedAt, pr.pr.CreatedAt)
				}
			}
			if key == stages.repo {
				in.Checks, in.Review = stages.checks, stages.review
			}
			b.Repos = append(b.Repos, in)
		}
	}
	return repoweight.Compute(b, setting.Settings())
}

// handleProducerRepoWeights serves GET /api/producers/repo-weights.
func (s *Server) handleProducerRepoWeights(w http.ResponseWriter, _ *http.Request) {
	jsonResponse(w, s.producerRepoWeights(time.Now().UTC()))
}

// handleProducerRepoWeightingPut serves
// PUT /api/config/governor/producer-repo-weighting: any of the keys of
// governor.producer_repo_weighting. An absent key is left alone, and null puts
// held_weight_percent or full_list_roles back to its default.
func (s *Server) handleProducerRepoWeightingPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	stored := &s.deps.Config.Governor.ProducerRepoWeighting
	prev, next := *stored, stored.Clone()
	if err := decodeBody(r, &next); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if err := next.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	*stored = next
	if status, err := s.saveConfigStrict(); err != nil {
		*stored = prev
		s.logger.Error("failed to persist config after producer weighting update", "error", err)
		jsonError(w, "producer weighting not saved: "+err.Error(), status)
		return
	}
	s.auditFromRequest(r, "config_producer_repo_weighting", auditDetail("section", "producer_repo_weighting", "settings", auditChange(repoWeightingText(prev), repoWeightingText(next))), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "enabled": next.Enabled, "stored": next, "in_force": next.Settings()})
}

// repoWeightingText is the settings in force in one audit value.
func repoWeightingText(c config.ProducerRepoWeightingConfig) string {
	v := c.Settings()
	return fmt.Sprintf("enabled %t; full weight to %v h; held back from %v h at %v; room under %d items; merges over %v", v.Enabled, v.FreeHours, v.HeldHours, v.HeldWeight, v.MinInFlight, c.Window())
}

// producerTurnRepos reads the worker's own list from the query.
func producerTurnRepos(list string) []string {
	var out []string
	for name := range strings.SplitSeq(list, ",") {
		if name = strings.TrimSpace(name); name != "" && len(out) < producerTurnMaxRepos {
			out = append(out, name)
		}
	}
	return out
}

// buzzsawStages is what Buzzsaw learned about its one configured repository.
// Every repository in one answer is hivecommons/buzzsaw#566.
type buzzsawStages struct {
	repo           string // lower case
	checks, review *repoweight.Stage
	wait           *repoweight.Stage // a job's, for a runner
	// split is a change's time in checks, in its two parts. A Buzzsaw older
	// than the split (hivecommons/buzzsaw#561) serves none.
	split *autobalance.FlowCISplit
}

// readBuzzsawStages takes the durations out of a panel document. What is
// missing stays nil, and the weight does without it.
func readBuzzsawStages(panel json.RawMessage, readAt time.Time) buzzsawStages {
	type median struct {
		P50 float64 `json:"p50"`
		N   int     `json:"n"`
	}
	var p struct {
		Repo       string     `json:"repo"`
		Since      time.Time  `json:"since"`
		Until      time.Time  `json:"until"`
		ComputedAt *time.Time `json:"computed_at"`
		ChangeCI   *struct {
			N       int      `json:"n"`
			Wall    float64  `json:"wall_minutes_p50"`
			Blocked *float64 `json:"blocked_waiting_minutes_p50"`
			Running *float64 `json:"running_minutes_p50"`
		} `json:"change_ci"`
		Review *struct {
			Wait     median `json:"wait_minutes"`
			InReview median `json:"in_review_minutes"`
		} `json:"review_time"`
		Queue *median `json:"queue_seconds"`
	}
	if len(panel) == 0 || json.Unmarshal(panel, &p) != nil {
		return buzzsawStages{}
	}
	if p.ComputedAt != nil {
		readAt = *p.ComputedAt
	}
	out := buzzsawStages{repo: strings.ToLower(p.Repo)}
	stage := func(minutes float64, samples int) *repoweight.Stage {
		return &repoweight.Stage{Minutes: minutes, Samples: samples, Window: p.Until.Sub(p.Since), Record: buzzsawStageRecord, AsOf: readAt.UTC().Format(time.RFC3339)}
	}
	if p.ChangeCI != nil && p.ChangeCI.N > 0 {
		out.checks = stage(p.ChangeCI.Wall, p.ChangeCI.N)
		// The split is read only where the field is there: a pointer, because
		// a Buzzsaw older than the split serves change_ci without it, and a
		// zero would read as a measured "no waiting".
		if p.ChangeCI.Blocked != nil && p.ChangeCI.Running != nil {
			out.split = &autobalance.FlowCISplit{
				Repo: out.repo, WallMinutes: p.ChangeCI.Wall, WaitingMinutes: *p.ChangeCI.Blocked, RunningMinutes: *p.ChangeCI.Running,
				Changes: p.ChangeCI.N, WindowHours: int(p.Until.Sub(p.Since).Hours() + 0.5), Record: buzzsawStageRecord,
			}
		}
	}
	if p.Queue != nil && p.Queue.N > 0 {
		out.wait = stage(p.Queue.P50/60, p.Queue.N)
	}
	if p.Review != nil {
		if n := min(p.Review.Wait.N, p.Review.InReview.N); n >= buzzsawMinReviews {
			out.review = stage(p.Review.Wait.P50+p.Review.InReview.P50, n)
		}
	}
	return out
}
