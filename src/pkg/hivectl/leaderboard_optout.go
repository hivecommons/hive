package hivectl

import (
	"bytes"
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
	// FeatureHivesLeaderboardOptOut means `hivectl hives optout <name>` can
	// set and clear the caller's leaderboard opt-out on a hive via
	// PUT /api/v1/contributor/me/leaderboard-opt-out (#25179, Forager H15).
	FeatureHivesLeaderboardOptOut = "hives.leaderboard_opt_out"

	leaderboardOptOutPath = "/api/v1/contributor/me/leaderboard-opt-out"
)

// ErrLeaderboardOptOutUnsupported means the hive has no opt-out endpoint.
var ErrLeaderboardOptOutUnsupported = errors.New("this hive does not offer the leaderboard opt-out")

type leaderboardOptOutResponse struct {
	LeaderboardOptOut bool `json:"leaderboard_opt_out"`
}

// SetContributorLeaderboardOptOut asks a hive to set (or, with optOut false,
// clear) the leaderboard opt-out of the contributor that owns token. The
// token is the only identity sent, and redirects are never followed, so it
// cannot change anyone's standing but the token owner's. It returns the
// stored state the hub echoed back.
//
// A hive that predates the endpoint answers 404, 405 or 501, or, through its
// GitHub-token catch-all, 401 naming a GitHub token; those return
// ErrLeaderboardOptOutUnsupported. Any other 401 is a bad, expired or revoked
// registration token.
func SetContributorLeaderboardOptOut(ctx context.Context, hub, token string, optOut bool, timeout time.Duration) (bool, error) {
	base, err := HubHTTPBase(hub)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(token) == "" {
		return false, errors.New("this hive profile has no registration token; run: hivectl hives reissue <name>")
	}
	if timeout <= 0 {
		timeout = defaultStatsTimeout
	}
	payload, err := json.Marshal(map[string]bool{"opt_out": optOut})
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+leaderboardOptOutPath, bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("ask %s to set the leaderboard opt-out: %w", base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, statsMaxBody))
	if err != nil {
		return false, fmt.Errorf("read the leaderboard opt-out answer from %s: %w", base, err)
	}
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusMethodNotAllowed, resp.StatusCode == http.StatusNotImplemented:
		return false, ErrLeaderboardOptOutUnsupported
	case resp.StatusCode == http.StatusUnauthorized && bytes.Contains(body, []byte(legacyCatchAllTokenText)):
		return false, ErrLeaderboardOptOutUnsupported
	case resp.StatusCode == http.StatusUnauthorized:
		return false, fmt.Errorf("%s refused the registration token (missing, expired or revoked); run: hivectl hives reissue <name>", base)
	default:
		return false, fmt.Errorf("%s answered the leaderboard opt-out with HTTP %d: %s", base, resp.StatusCode, truncateForMessage(string(body)))
	}
	var parsed leaderboardOptOutResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, fmt.Errorf("%s returned a non-JSON leaderboard opt-out answer: %s", base, truncateForMessage(string(body)))
	}
	return parsed.LeaderboardOptOut, nil
}
