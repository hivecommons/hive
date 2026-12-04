package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// handleAnthropicReroute performs MITM on an Anthropic API connection and
// reroutes requests to a self-hosted vLLM/llm-d endpoint, translating
// between Anthropic and OpenAI API formats.
func (p *GitHubProxy) handleAnthropicReroute(conn net.Conn, r *http.Request, host, agentName string, route *InferenceRoute) {
	p.logger.Info("inference reroute", "agent", agentName, "backend", route.Backend, "host", host)

	if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		p.logger.Error("inference reroute: CONNECT response failed", "error", err)
		return
	}

	tlsCert, err := p.forgeCert(host)
	if err != nil {
		p.logger.Error("inference reroute: forge cert failed", "host", host, "error", err)
		return
	}

	tlsConn := tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
	})
	_ = conn.SetDeadline(time.Now().Add(clientTLSHandshakeTimeout))
	handshakeErr := tlsConn.Handshake()
	_ = conn.SetDeadline(time.Time{})
	if handshakeErr != nil {
		p.logger.Warn("inference reroute: TLS handshake failed", "error", handshakeErr)
		return
	}
	defer func() { _ = tlsConn.Close() }()

	clientBuf := bufio.NewReader(tlsConn)
	for {
		_ = tlsConn.SetReadDeadline(time.Now().Add(httpReadTimeout))
		req, err := http.ReadRequest(clientBuf)
		_ = tlsConn.SetReadDeadline(time.Time{})
		if err != nil {
			p.logTimeout("inference reroute: client request read timed out", err, "agent", agentName)
			return
		}

		p.handleInferenceRequest(tlsConn, req, agentName, route)
	}
}

// handleInferenceRequest translates a single Anthropic API request and
// forwards it to the inference backend.
func (p *GitHubProxy) handleInferenceRequest(conn net.Conn, req *http.Request, agentName string, route *InferenceRoute) {
	p.noteInferenceRequest(agentName, req.Method, req.URL.Path)
	route = p.routeWithEntitledModel(routeWithCurrentKey(route), agentName)
	_ = conn.SetReadDeadline(time.Now().Add(httpReadTimeout))
	body, err := io.ReadAll(req.Body)
	_ = conn.SetReadDeadline(time.Time{})
	if req.Body != nil {
		_ = req.Body.Close()
	}
	if err != nil {
		p.logTimeout("inference reroute: request body read timed out", err, "agent", agentName)
		p.writeHTTPError(conn, http.StatusBadGateway, "failed to read request body")
		return
	}

	// Only POST /v1/messages is an inference call. The Claude Code CLI also
	// sends telemetry batches, error reports, and count_tokens to this host;
	// translating those bodies produced {"messages": null} and a gateway 400
	// per call, charged against the provider's request rate limit.
	if kind := classifyInferencePath(req.Method, req.URL.Path); kind != inferencePathMessages {
		status, respBody := p.localInferenceResponse(kind, req.Method, req.URL.Path, body, agentName)
		writeLocalInferenceResponse(conn, status, respBody)
		return
	}

	// ADR-0027 P1 (hive#21093): one metadata-only usage row per inference
	// request, emitted once on every return path below.
	wireReq := p.beginWireUsage(agentName, route.Backend, route.Model, route.Backend)
	defer wireReq.finish()

	openaiBody, streamRequested, err := translateAnthropicToOpenAI(body, route.Model, route.MaxContextLen, resolveInferencePreamble(route, agentName))
	if err != nil {
		p.logTranslateFailure(agentName, err)
		p.recordAgentInferenceError(agentName, "translation error: "+err.Error(), 0)
		p.writeHTTPError(conn, http.StatusBadGateway, "translation error: "+err.Error())
		return
	}

	upstreamURL := config.LiteLLMChatCompletionsURL(route.Endpoint)
	upstreamReq, err := http.NewRequestWithContext(req.Context(), "POST", upstreamURL, bytes.NewReader(openaiBody))
	if err != nil {
		p.writeHTTPError(conn, http.StatusBadGateway, "failed to create upstream request")
		return
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	applyInferenceAuth(upstreamReq, route)

	p.logger.Info("inference forward", "agent", agentName, "backend", route.Backend, "model", route.Model, "url", upstreamURL)

	client, err := inferenceHTTPClient(route)
	if err != nil {
		p.logger.Error("inference client setup failed", "agent", agentName, "error", err)
		p.writeHTTPError(conn, http.StatusBadGateway, "inference client setup failed: "+err.Error())
		return
	}
	// As on the loopback translator: a streaming request gets its 200,
	// message_start and pings before the upstream answers (#19793).
	var stream *anthropicStream
	if streamRequested {
		stream, err = startAnthropicSSEConn(conn, route.Model)
		if err != nil {
			return
		}
		stream.keepAlive(inferenceStreamPingInterval())
		defer stream.Close()
	}
	resp, err := client.Do(upstreamReq)
	if err == nil {
		resp = retryInferenceOnOverload(req.Context(), p.logger, client, route, agentName, upstreamURL, openaiBody, resp, wireReq.attempt)
		resp, route = p.retryInferenceOnAuthFailure(req.Context(), client, route, agentName, upstreamURL, openaiBody, resp, wireReq.attempt)
	}
	if err != nil {
		noteInferenceSendError(p.logger, agentName, route, err)
		p.logger.Error("inference upstream failed", "agent", agentName, "url", upstreamURL, "error", err)
		if p.gatewayHealth != nil {
			p.gatewayHealth.RecordEndpointError(route.Backend, route.Endpoint, err, time.Now())
		}
		unreachableMsg := inferenceBackendUnreachableMessage(err, upstreamURL)
		p.recordAgentInferenceError(agentName, unreachableMsg, 0)
		if stream != nil {
			stream.fail(http.StatusBadGateway, unreachableMsg)
			return
		}
		p.writeHTTPError(conn, http.StatusBadGateway, unreachableMsg)
		return
	}
	applyInferenceIdleTimeout(p.logger, resp, agentName, route)
	defer func() { _ = resp.Body.Close() }()
	wireReq.setProviderRequestID(wireProviderRequestID(resp.Header))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(resp.Body)
		p.recordInferenceResponseError(route, agentName, upstreamURL, resp, errBody)
		backendMsg := inferenceBackendErrorMessage(resp.StatusCode, errBody, upstreamURL, resp.Header.Get("Server"))
		p.recordAgentInferenceError(agentName, backendMsg, resp.StatusCode)
		status, errorType := inferenceAnthropicErrorStatus(resp.StatusCode, errBody)
		if stream != nil {
			stream.fail(status, backendMsg)
			return
		}
		anthropicErr := &http.Response{
			StatusCode: status,
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
				`{"type":"error","error":{"type":"%s","message":"%s"}}`,
				errorType, jsonEscape(backendMsg)))),
		}
		_ = anthropicErr.Write(conn)
		return
	}

	// A 2xx means the gateway accepted the key — clear any latched
	// inference-auth failure so a hive whose key was fixed self-heals.
	p.recordInferenceSuccessFor(route)
	p.clearAgentInferenceError(agentName)

	isStreaming := strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")

	if isStreaming {
		if stream == nil {
			// The upstream streams a response the CLI did not ask to stream:
			// relay it as a stream, as before.
			if stream, err = startAnthropicSSEConn(conn, route.Model); err != nil {
				return
			}
		}
		usage, err := stream.relayOpenAISSE(resp.Body)
		if err != nil {
			p.logger.Error("inference SSE translation failed", "agent", agentName, "error", err)
		}
		p.recordGatewayUsage(agentName, route.Model, usage)
		wireReq.observeUsage(usage.Input, usage.Output, usage.Cached, 0)
		if err == nil {
			wireReq.succeed()
		}
		return
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		if stream != nil {
			stream.fail(http.StatusBadGateway, "failed to read inference response")
			return
		}
		p.writeHTTPError(conn, http.StatusBadGateway, "failed to read inference response")
		return
	}

	usage := extractOpenAIUsageDetailed(respBody)
	p.recordGatewayUsage(agentName, route.Model, usage)
	wireReq.observeUsage(usage.Input, usage.Output, usage.Cached, 0)

	if stream != nil {
		// The upstream answered the streaming request with one JSON body:
		// send it as the rest of the stream.
		if err := stream.relayOpenAIResponse(respBody, route.Model); err != nil {
			p.logger.Error("inference translate response failed", "agent", agentName, "error", err)
			return
		}
		wireReq.succeed()
		return
	}

	translated, err := translateOpenAIResponseToAnthropic(respBody, route.Model)
	if err != nil {
		p.logger.Error("inference translate response failed", "agent", agentName, "error", err)
		p.writeHTTPError(conn, http.StatusBadGateway, "response translation error")
		return
	}

	wireReq.succeed()
	httpResp := &http.Response{
		StatusCode: http.StatusOK,
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(translated)),
	}
	_ = httpResp.Write(conn)
}
