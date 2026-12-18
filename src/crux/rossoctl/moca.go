// Package rossoctl provides an isolated moca Preview pilot, not a selectable
// Hive runtime on its own (backend.go wraps it). It implements crux.Lifecycle, crux.Observer and crux.Kicker.
package rossoctl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
)

// MocaVersion is the Preview harness version this adapter speaks.
const MocaVersion = "v0.12.1"

const (
	requestTimeout = 15 * time.Second
	turnTimeout    = 35 * time.Minute
	maxTurnText    = 512 << 10
)

type mocaClient struct {
	control, harness, token string
	http                    http.Client
}

func baseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("expected an absolute base URL without credentials, query or fragment")
	}
	host := u.Hostname()
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())) {
		return "", errors.New("HTTPS required except on loopback")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (m *mocaClient) request(ctx context.Context, method, endpoint, token, accept string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := m.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return res, nil
}

func (m *mocaClient) checkVersion(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := m.request(ctx, http.MethodGet, m.harness+"/health", "", "", nil)
	if err != nil {
		return fmt.Errorf("moca health: %w", err)
	}
	defer res.Body.Close()
	if res.Header.Get("X-Moca-Version") != MocaVersion {
		return fmt.Errorf("moca harness must advertise %s in X-Moca-Version", MocaVersion)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	return err
}

type session struct {
	ID    string `json:"sessionId"`
	Token string `json:"token"`
}

func (m *mocaClient) newSession(ctx context.Context) (session, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var s session
	res, err := m.request(ctx, http.MethodPost, m.control+"/v1/sessions", m.token, "application/json", []byte("{}"))
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(io.LimitReader(res.Body, 16<<10))
	if err := dec.Decode(&s); err != nil || s.ID == "" || s.Token == "" {
		return session{}, errors.New("invalid moca session response")
	}
	return s, nil
}

func (m *mocaClient) turn(ctx context.Context, prompt string) (string, error) {
	if err := m.checkVersion(ctx); err != nil {
		return "", err
	}
	// Never accept or cache a session ID. Only the token from this creation
	// can authorize the kick; nothing returned by a turn becomes input to one.
	s, err := m.newSession(ctx)
	if err != nil {
		return "", fmt.Errorf("create moca session: %w", err)
	}
	body, err := json.Marshal(struct {
		Prompt    string `json:"prompt"`
		SessionID string `json:"sessionId"`
	}{prompt, s.ID})
	if err != nil {
		return "", err
	}
	// Streaming without detachable:true makes disconnect cancel the server's
	// turn. The synchronous JSON response does not offer that guarantee.
	res, err := m.request(ctx, http.MethodPost, m.harness+"/turn", s.Token, "text/event-stream", body)
	if err != nil {
		return "", fmt.Errorf("moca turn: %w", err)
	}
	defer res.Body.Close()
	if media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); media != "text/event-stream" {
		return "", errors.New("moca turn did not return an event stream")
	}
	text, err := readTurn(res.Body, s.ID)
	if err != nil {
		return "", err
	}
	return logscrub.RedactPaneTokens(strings.NewReplacer(m.token, "[REDACTED]", s.Token, "[REDACTED]").Replace(text)), nil
}

// The pinned server emits one JSON object per SSE data line. Only assistant
// text belongs in Observer output; do not retain tool calls or thinking.
func readTurn(body io.Reader, sessionID string) (string, error) {
	scan := bufio.NewScanner(body)
	scan.Buffer(make([]byte, 4096), maxTurnText)
	var text strings.Builder
	for scan.Scan() {
		data, ok := bytes.CutPrefix(scan.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		var frame struct {
			Type       string `json:"type"`
			Delta      string `json:"delta"`
			SessionID  string `json:"sessionId"`
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			return "", errors.New("invalid moca turn event")
		}
		switch frame.Type {
		case "text":
			if len(frame.Delta) > maxTurnText-text.Len() {
				return "", errors.New("moca turn output exceeded the archive limit")
			}
			text.WriteString(frame.Delta)
		case "done":
			if frame.SessionID != sessionID {
				return "", errors.New("moca completed a different session")
			}
			switch frame.StopReason {
			case "stop", "end_turn":
				return text.String(), nil
			case "length", "max_tokens":
				return "", errors.New("moca turn reached its output token limit")
			}
			return "", errors.New("moca turn has an unrecognized completion reason")
		case "error":
			return "", errors.New("moca turn failed or was aborted")
		}
	}
	if err := scan.Err(); err != nil {
		return "", fmt.Errorf("read moca turn: %w", err)
	}
	return "", errors.New("moca turn ended before a terminal event")
}
