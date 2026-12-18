package hivectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// FeatureHivesStats means `hivectl hives stats <name>` shows the
	// contributor's own standing on a hive, read from the hub's
	// GET /api/v1/contributor/me/stats (#25051, Forager H15).
	FeatureHivesStats = "hives.stats"

	// ContributorStatsSchema is the schema name of the stats object a hub
	// returns and `hivectl hives stats -o json` prints; the version this
	// hivectl reads is ContributorStatsVersion.
	ContributorStatsSchema   = "hive.contributor.stats"
	ContributorStatsVersion  = 1
	ContributorStatsSchemaV1 = "hive.contributor.stats/v1"

	contributorStatsPath    = "/api/v1/contributor/me/stats"
	defaultStatsTimeout     = 10 * time.Second
	statsMaxBody            = 1 << 20
	legacyCatchAllTokenText = "GitHub token"
)

// ErrStatsUnsupported means the hive has no stats endpoint.
var ErrStatsUnsupported = errors.New("this hive does not offer stats")

// ContributorStatsNext is what the next trust tier asks for.
type ContributorStatsNext struct {
	Name     string         `json:"name" yaml:"name"`
	Requires []string       `json:"requires" yaml:"requires"`
	Progress map[string]int `json:"progress" yaml:"progress"`
}

// ContributorStatsTier is the caller's trust tier.
type ContributorStatsTier struct {
	Name   string                `json:"name" yaml:"name"`
	Allows []string              `json:"allows" yaml:"allows"`
	Next   *ContributorStatsNext `json:"next" yaml:"next"`
}

// ContributorStatsLeaderboard is the caller's position; the whole object is
// nil when the contributor opted out of the leaderboard.
type ContributorStatsLeaderboard struct {
	Rank    int  `json:"rank" yaml:"rank"`
	Of      int  `json:"of" yaml:"of"`
	OptedIn bool `json:"opted_in" yaml:"opted_in"`
}

// ContributorStats is the hive.contributor.stats/v1 object. Fields a newer
// hub adds are ignored on read.
type ContributorStats struct {
	Schema         string                       `json:"schema" yaml:"schema"`
	Contributor    string                       `json:"contributor" yaml:"contributor"`
	Window         string                       `json:"window" yaml:"window"`
	TasksCompleted int                          `json:"tasks_completed" yaml:"tasks_completed"`
	PRsOpened      int                          `json:"prs_opened" yaml:"prs_opened"`
	PRsMerged      int                          `json:"prs_merged" yaml:"prs_merged"`
	Tier           ContributorStatsTier         `json:"tier" yaml:"tier"`
	Leaderboard    *ContributorStatsLeaderboard `json:"leaderboard" yaml:"leaderboard"`
}

// FetchContributorStats asks a hive for the stats of the contributor that
// owns token. The token is the only identity sent, and redirects are never
// followed so it cannot leave the hub it was saved for.
//
// A hive that predates the endpoint answers 404, or, through its GitHub-token
// catch-all, 401 naming a GitHub token; both return ErrStatsUnsupported. Any
// other 401 is a bad, expired or revoked registration token.
func FetchContributorStats(ctx context.Context, hub, token string, timeout time.Duration) (ContributorStats, error) {
	base, err := HubHTTPBase(hub)
	if err != nil {
		return ContributorStats{}, err
	}
	if strings.TrimSpace(token) == "" {
		return ContributorStats{}, errors.New("this hive profile has no registration token; run: hivectl hives reissue <name>")
	}
	if timeout <= 0 {
		timeout = defaultStatsTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+contributorStatsPath, nil)
	if err != nil {
		return ContributorStats{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ContributorStats{}, fmt.Errorf("ask %s for stats: %w", base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, statsMaxBody))
	if err != nil {
		return ContributorStats{}, fmt.Errorf("read stats from %s: %w", base, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ContributorStats{}, ErrStatsUnsupported
	case resp.StatusCode == http.StatusUnauthorized && strings.Contains(string(body), legacyCatchAllTokenText):
		return ContributorStats{}, ErrStatsUnsupported
	case resp.StatusCode == http.StatusUnauthorized:
		return ContributorStats{}, fmt.Errorf("%s refused the registration token (missing, expired or revoked); run: hivectl hives reissue <name>", base)
	case resp.StatusCode != http.StatusOK:
		return ContributorStats{}, fmt.Errorf("%s answered stats with HTTP %d: %s", base, resp.StatusCode, truncateForMessage(string(body)))
	}
	var stats ContributorStats
	if err := json.Unmarshal(body, &stats); err != nil {
		return ContributorStats{}, fmt.Errorf("%s returned non-JSON stats: %s", base, truncateForMessage(string(body)))
	}
	if stats.Schema != ContributorStatsSchemaV1 {
		return ContributorStats{}, fmt.Errorf("%s returned stats schema %q; this hivectl reads %s (upgrade hivectl)", base, stats.Schema, ContributorStatsSchemaV1)
	}
	return stats, nil
}
