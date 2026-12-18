package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/hubtunnel"
)

func (s *HubServer) askTunnelAllowed(hiveID, actor string) bool {
	hive, registered := s.selfService.get(hiveID)
	allowed, selfHosted := s.relayAllowsHive(hiveID)
	return registered && allowed && selfHosted && selfServiceOwns(hive, actor)
}

func (s *HubServer) askTunnelReady(hiveID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if h.ID == hiveID {
			return h.HubTunnel != nil && h.HubTunnel.Up && !s.tunnels.Disabled && s.tunnels.Connected(hiveID)
		}
	}
	return false
}

func (s *HubServer) requireAskTunnel(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAskSession(func(w http.ResponseWriter, r *http.Request) {
		hiveID := r.PathValue("hiveID")
		if !isValidName(hiveID) || !s.askTunnelAllowed(hiveID, s.customerShareSession(r)) {
			writeJSONError(w, http.StatusForbidden, "Ask is not available for this hive")
			return
		}
		if !s.askTunnelReady(hiveID) {
			writeAskTunnelUnreachable(w)
			return
		}
		next(w, r)
	})
}

func writeAskTunnelUnreachable(w http.ResponseWriter) {
	writeAskJSON(w, http.StatusBadGateway, askai.Result{
		Outcome: askai.OutcomeUpstreamError,
		Message: "Hive unreachable: its tunnel is down or not responding. Try again after it reconnects.",
	})
}

func (s *HubServer) handleAskTunnel(w http.ResponseWriter, r *http.Request) {
	hiveID := r.PathValue("hiveID")
	path := strings.TrimPrefix(r.URL.Path, "/h/"+hiveID)
	if !hubtunnel.IsAskRequest(r.Method, path) {
		http.NotFound(w, r)
		return
	}
	// Rebuild the request and response. The spoke must never get hub cookies,
	// and a self-hosted spoke cannot set hub cookies or serve active content.
	body := http.MaxBytesReader(w, r.Body, maxAskBody)
	data, err := io.ReadAll(body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid Ask request body")
		return
	}
	// The spoke URL is a literal, never built from the request path: the host
	// is a placeholder and the dial below always goes over this hive's tunnel.
	var target string
	switch path {
	case "/api/ask/status":
		target = "http://spoke/api/ask/status"
	case "/api/ask/consent":
		target = "http://spoke/api/ask/consent"
	default: // "/api/ask", the only other path IsAskRequest admits
		target = "http://spoke/api/ask"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(data))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid Ask request")
		return
	}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set(hubtunnel.AskActorHeader, s.customerShareSession(r))
	transport := &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return s.tunnels.Dial(ctx, hiveID) },
		DisableKeepAlives: true,
	}
	s.logger.Info("audit: hub tunnel", "hive", hiveID, "event", "tunnel_request", "detail", r.Method+" "+path)
	resp, err := transport.RoundTrip(out)
	if err != nil {
		writeAskTunnelUnreachable(w)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		writeJSONError(w, resp.StatusCode, http.StatusText(resp.StatusCode))
		return
	}
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || !json.Valid(raw) || resp.StatusCode != http.StatusOK {
		writeAskTunnelUnreachable(w)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeAskJSON(w, http.StatusOK, json.RawMessage(raw))
}

func (s *HubServer) handleAskTunnelPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The hive ID was validated by requireAskTunnel before entering the page.
	fmt.Fprintf(w, `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Ask Hive</title><link rel="stylesheet" href="/ask-panel.css">
<body><main><p><a href="/fleet">Back to My Hives</a></p><h1>Ask Hive: %s</h1>
<p id="ask-fallback">Ask must be enabled on this hive, and your account must have access.</p>
<span id="hive-ask-slot"></span></main>
<script src="/ask-panel.js" defer data-ask-slot="hive-ask-slot" data-ask-base="/h/%s/api/ask" data-ask-docs="%s" data-ask-fallback="ask-fallback"></script>
</body></html>`, r.PathValue("hiveID"), r.PathValue("hiveID"), askai.DocsHomeURL)
}
