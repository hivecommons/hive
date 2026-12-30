package dashboard

import (
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Where an item came from, for two readers of one answer
// (hivecommons/hive#27916): the "Who has been on this" block of the "Let hive
// decide" dialog, and the small icon every activity monitor row carries. Both
// are filled by itemProvenanceFor and by nothing else, so they cannot disagree.

// itemProvenance is embedded in the dialog's plan and is the whole body of
// GET /api/repos/{owner}/{repo}/items/{number}/provenance.
type itemProvenance struct {
	// Opened is who opened the item; nil when the board does not list it.
	Opened *itemOpened `json:"opened,omitempty"`
	// Clankers is every contributor the hive can prove touched this item,
	// newest first and one entry per contributor (delegated_actors.go names
	// the four records it reads). It is computed per request and is never part
	// of the cached plan: a contributor who just reviewed appears on the next
	// open.
	Clankers []delegatedActor `json:"clankers,omitempty"`
	// Attempts are the workers' turns on a pull request that needed a push,
	// newest first, each with how it ended (fix_attempts.go).
	Attempts []itemAttempt `json:"attempts,omitempty"`
}

// itemOpened is the opening of an item as the board's own row records it.
// Every field is left out when the row does not carry it.
type itemOpened struct {
	By string `json:"by,omitempty"`
	// Kind is human, clanker or hive (StageTrackerItem.AuthorKind).
	Kind string `json:"kind,omitempty"`
	// Agent is the hive agent that opened it: the pull request's attribution,
	// or the item's origin label.
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
	At    string `json:"at,omitempty"`
}

// itemProvenanceFor is the one source of an item's provenance. It reads the
// hive's own records and makes no GitHub request.
func (s *Server) itemProvenanceFor(repo string, number int, now time.Time) itemProvenance {
	return itemProvenance{
		Opened:   s.itemOpenedOnBoard(repo, number),
		Clankers: s.delegatedActorsCached(repo, number, now),
		Attempts: s.itemAttemptsFor(repo, number),
	}
}

// itemOpenedOnBoard reads the opening from the last tracker build, the same
// row the board draws. GitHub numbers issues and pull requests in one series,
// so repo and number name one item.
func (s *Server) itemOpenedOnBoard(repo string, number int) *itemOpened {
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	for i := range s.stageTrackerCache.items {
		it := &s.stageTrackerCache.items[i]
		if it.Number == number && strings.EqualFold(it.Repo, repo) {
			return itemOpenedFrom(it)
		}
	}
	return nil
}

// stageTrackerIssueAuthorKind is the author kind of an issue row.
func stageTrackerIssueAuthorKind(author string, human bool, isClankerOwner func(string) bool) (kind, source string) {
	if human {
		kind, source = authorKindHuman, authorKindSrcInfer
	} else if strings.HasSuffix(strings.ToLower(author), botLoginSuffix) {
		kind, source = authorKindHive, authorKindSrcInfer
	}
	return stageTrackerRegistryAuthorKind(kind, source, author, isClankerOwner)
}

// stageTrackerIssueOrigin is the producer an issue's labels name: the source
// of its origin/* label, else its agent lane.
func stageTrackerIssueOrigin(labels []string) string {
	if l, ok := config.FirstOriginLabel(labels); ok {
		return config.OriginSourceOf(l)
	}
	for _, l := range labels {
		if canonical, ok := config.CanonicalAgentLaneLabel(l); ok {
			return config.OriginSourceOf(canonical)
		}
	}
	return ""
}

func itemOpenedFrom(it *StageTrackerItem) *itemOpened {
	o := itemOpened{
		By:    strings.TrimPrefix(strings.TrimSpace(it.Author), "@"),
		Kind:  it.AuthorKind,
		Agent: firstNonEmpty(it.attrAgent, it.Origin),
		Model: it.attrModel,
	}
	if o.By == "" && o.Agent == "" {
		return nil
	}
	if it.CreatedAt != nil && !it.CreatedAt.IsZero() {
		o.At = it.CreatedAt.UTC().Format(time.RFC3339)
	}
	return &o
}

// handleRepoItemProvenance answers a row's provenance icon. It is asked on the
// first hover, not with every tracker payload: the projection reads the review
// artifact and the rework log, which is cheap once and not for every row of
// every refresh.
func (s *Server) handleRepoItemProvenance(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	jsonResponse(w, s.itemProvenanceFor(owner+"/"+repoName, number, time.Now()))
}
