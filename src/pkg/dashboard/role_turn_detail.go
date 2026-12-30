package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// What a turn of a Clanker-run role worked on and left behind, as far as its
// worker says: the worker's own name, the repository the turn focused on, and
// the issues and pull requests it opened by name. The counts on the turn
// record stay what they were; these are the items behind them, so the roster
// can link them. Display only.

const (
	// roleTurnMaxRefs bounds the items one report may name of each kind.
	roleTurnMaxRefs = 50
	// roleTurnNoEndStatus is shown for a turn whose worker never reported its
	// end and that is past the time it could still be running (roleTurnOpen).
	roleTurnNoEndStatus = "no end reported"
	// roleTurnCountsReason starts the reason a lane worker releases a producer
	// turn with ("filed=1 verified=1"). It repeats the counts.
	roleTurnCountsReason = "filed="
)

// roleTurnDetail is the optional part of a turn report. An empty field changes
// nothing on the record.
type roleTurnDetail struct {
	Instance string
	Repo     string
	Issues   []string
	Pulls    []string
}

// roleTurnRefs keeps the well-formed "owner/repo#number" names of refs, once
// each and at most roleTurnMaxRefs of them.
func roleTurnRefs(refs []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if _, _, ok := splitRoleTurnRef(ref); !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		if out = append(out, ref); len(out) == roleTurnMaxRefs {
			break
		}
	}
	return out
}

func splitRoleTurnRef(ref string) (repo string, number int, ok bool) {
	repo, num, found := strings.Cut(ref, "#")
	number, err := strconv.Atoi(num)
	ok = found && err == nil && number > 0 && len(repo) <= externalWorkerPresenceMaxRepoLen && externalWorkerRepoRE.MatchString(repo)
	return repo, number, ok
}

// noteDetail records what the worker of turnID says about it. It changes
// nothing when turnID is not the role's current turn.
func (st *roleTurnStore) noteDetail(role, turnID string, d roleTurnDetail) {
	if st == nil || turnID == "" {
		return
	}
	if d.Instance = strings.TrimSpace(d.Instance); !externalWorkerInstanceRE.MatchString(d.Instance) {
		d.Instance = ""
	}
	if d.Repo = strings.TrimSpace(d.Repo); len(d.Repo) > externalWorkerPresenceMaxRepoLen || !externalWorkerRepoRE.MatchString(d.Repo) {
		d.Repo = ""
	}
	d.Issues, d.Pulls = roleTurnRefs(d.Issues), roleTurnRefs(d.Pulls)
	if d.Instance == "" && d.Repo == "" && len(d.Issues)+len(d.Pulls) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	if !ok || rec.TurnID != turnID {
		return
	}
	if d.Instance != "" {
		rec.Instance = d.Instance
	}
	if d.Repo != "" {
		rec.Repo = d.Repo
	}
	if len(d.Issues) > 0 {
		rec.Issues = d.Issues
	}
	if len(d.Pulls) > 0 {
		rec.Pulls = d.Pulls
	}
	st.records[role] = rec
	st.persistLocked()
}

// noteLaneTurnIssues records the issues a cadence-lane worker names as it
// releases its turn. Call it before the release closes the turn.
func (s *Server) noteLaneTurnIssues(role string, refs []string) {
	if rec, ok := s.roleTurns().get(role); ok && rec.Transport == roleTurnTransportLane {
		s.roleTurns().noteDetail(role, rec.TurnID, roleTurnDetail{Issues: refs})
	}
}

// roleTurnItemView is one item a turn opened, with its link when the
// repository's forge is known.
type roleTurnItemView struct {
	Ref string `json:"ref"`
	URL string `json:"url,omitempty"`
}

func roleTurnItemViews(cfg *config.Config, refs []string, kind string) []roleTurnItemView {
	var out []roleTurnItemView
	for _, ref := range refs {
		if repo, number, ok := splitRoleTurnRef(ref); ok {
			out = append(out, roleTurnItemView{Ref: ref, URL: clankerLaneItemURL(cfg, FrontendClankerAgentItem{Repo: repo, Number: number, Kind: kind})})
		}
	}
	return out
}

// statusRoleTurns completes info's turns for the payload: the newest finished
// one, and the current one's status when its worker is past reporting an end.
// The same rule (roleTurnOpen) decides whether the roster lists the turn as
// running, so a row and its hover agree.
func (s *Server) statusRoleTurns(info roleCadenceInfo, now time.Time) roleCadenceInfo {
	info.LastFinishedTurn = s.lastFinishedTurnView(info.Role)
	if rec, ok := s.roleTurns().get(info.Role); ok && info.LastTurn != nil && rec.TurnID == info.LastTurn.TurnID &&
		rec.Transport == roleTurnTransportOneShot && rec.FinishedAt.IsZero() && !roleTurnOpen(rec, now) {
		info.LastTurn.Status = roleTurnNoEndStatus
	}
	return info
}
