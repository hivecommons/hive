package hivectl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// WaitingSchemaV1 is the schema of one hive's waiting list, as the hub
	// serves it and as `hivectl hives waiting -o json` repeats it per hive
	// (#25003, #24846 H17).
	WaitingSchemaV1 = "hive.contributor.waiting/v1"
	// WaitingReportSchemaV1 is the schema of the multi-hive report.
	WaitingReportSchemaV1 = "hive.waiting/v1"

	// FeatureHivesWaiting means `hivectl hives waiting` lists what is waiting
	// on this contributor, one list per hive (#24846 H17).
	FeatureHivesWaiting = "hives.waiting"

	WaitingStatusOK          = "ok"
	WaitingStatusUnsupported = "unsupported"
	WaitingStatusError       = "error"

	waitingPath           = "/api/v1/contributor/me/waiting"
	waitingBodyLimit      = 4 << 20
	waitingDefaultTimeout = 10 * time.Second
)

// WaitingItem is one thing a hive is waiting on the contributor for.
type WaitingItem struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Contributor string     `json:"contributor"`
	Hive        string     `json:"hive"`
	Repo        string     `json:"repo"`
	Number      int        `json:"number"`
	URL         string     `json:"url"`
	Summary     string     `json:"summary"`
	StartedAt   time.Time  `json:"started_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
}

// HiveWaiting is one hive's entry in the report. Status is ok, unsupported (the
// hub has no waiting endpoint) or error (Error says why).
type HiveWaiting struct {
	Name   string        `json:"name"`
	Hub    string        `json:"hub"`
	Status string        `json:"status"`
	Error  string        `json:"error,omitempty"`
	Items  []WaitingItem `json:"items"`
}

// WaitingReport is the `hivectl hives waiting -o json` payload.
type WaitingReport struct {
	Schema string        `json:"schema"`
	Hives  []HiveWaiting `json:"hives"`
}

type waitingResponse struct {
	Items []WaitingItem `json:"items"`
}

// FetchWaiting asks one hub for the caller's open waiting items. A hub that
// answers 404, 405 or 501 has no such endpoint: the result is status
// unsupported with a nil error, so callers can tell it from a real failure.
func FetchWaiting(ctx context.Context, hub, token string, timeout time.Duration) (string, []WaitingItem, error) {
	base, err := HubHTTPBase(hub)
	if err != nil {
		return WaitingStatusError, nil, err
	}
	if timeout <= 0 {
		timeout = waitingDefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+waitingPath, nil)
	if err != nil {
		return WaitingStatusError, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return WaitingStatusError, nil, fmt.Errorf("ask %s what is waiting: %w", base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return WaitingStatusUnsupported, nil, nil
	default:
		return WaitingStatusError, nil, fmt.Errorf("%s answered the waiting list with HTTP %d", base, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, waitingBodyLimit))
	if err != nil {
		return WaitingStatusError, nil, err
	}
	var parsed waitingResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return WaitingStatusError, nil, fmt.Errorf("%s returned a non-JSON waiting list: %s", base, truncateForMessage(string(body)))
	}
	if parsed.Items == nil {
		parsed.Items = []WaitingItem{}
	}
	return WaitingStatusOK, parsed.Items, nil
}
