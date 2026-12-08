package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// errNoInferenceModel is the translator's refusal when neither the agent nor
// the gateway names a model: an operator configuration condition, not a
// provider failure (hivecommons/hive#16170).
var errNoInferenceModel = errors.New("no inference model configured: select an agent model or set the gateway default_model in Model Gateways")

// translateAnthropicToOpenAI converts an Anthropic Messages API request body
// into an OpenAI Chat Completions API request body, overriding the model.
// maxContextLen is the model's max context window (0 = no cap).
// preamble, when non-empty, is prepended to the system message to steer
// open-source models toward agentic tool-calling behaviour. Pass "" to
// leave the system prompt unchanged (used by tests and non-inference paths).
// stream reports whether the CLI asked for a streamed response.
func translateAnthropicToOpenAI(body []byte, targetModel string, maxContextLen int, preamble string) (out []byte, stream bool, err error) {
	return translateAnthropicToOpenAIWithEffort(body, targetModel, maxContextLen, preamble, "")
}

// translateInferenceRequest translates body for route: the route's model,
// context window, preamble and reasoning effort.
func translateInferenceRequest(body []byte, route *InferenceRoute, agentName string) (out []byte, stream bool, err error) {
	return translateInferenceRequestCompacting(body, route, agentName, nil)
}

// translateInferenceRequestCompacting is translateInferenceRequest that also
// caps and spills oversized tool_result blocks with c (hivecommons/hive#22342).
// A nil compactor leaves every block verbatim.
func translateInferenceRequestCompacting(body []byte, route *InferenceRoute, agentName string, c *toolResultCompactor) (out []byte, stream bool, err error) {
	return translateAnthropicToOpenAICompacting(body, route.Model, route.MaxContextLen, resolveInferencePreamble(route, agentName), route.ReasoningEffort, c)
}

// translateAnthropicToOpenAIWithEffort is translateAnthropicToOpenAI that
// also sets the OpenAI `reasoning_effort` field when effort is non-empty
// (hivecommons/hive#21416). Empty effort omits the field, leaving the
// gateway's default in charge.
func translateAnthropicToOpenAIWithEffort(body []byte, targetModel string, maxContextLen int, preamble, effort string) (out []byte, stream bool, err error) {
	return translateAnthropicToOpenAICompacting(body, targetModel, maxContextLen, preamble, effort, nil)
}

// translateAnthropicToOpenAICompacting is translateAnthropicToOpenAIWithEffort
// that compacts oversized tool_result blocks with c when non-nil. Only the
// proxy builds requests through this path; a CLI talking to its provider
// directly is never touched.
func translateAnthropicToOpenAICompacting(body []byte, targetModel string, maxContextLen int, preamble, effort string, c *toolResultCompactor) (out []byte, stream bool, err error) {
	// The CLI's model is a Claude alias, not necessarily a gateway model ID.
	// Never use it as a fallback or send an empty model to the provider.
	if strings.TrimSpace(targetModel) == "" {
		return nil, false, errNoInferenceModel
	}
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, fmt.Errorf("unmarshal anthropic request: %w", err)
	}

	openaiReq := openaiRequest{
		Model:           targetModel,
		Stream:          req.Stream,
		ReasoningEffort: strings.TrimSpace(effort),
	}
	if req.Stream {
		// Request the terminal usage chunk so streamed inference responses
		// carry token counts we can attribute to the agent.
		openaiReq.StreamOptions = &openaiStreamOptions{IncludeUsage: true}
	}

	var totalChars int

	if len(req.System) > 0 {
		systemText := extractSystemText(req.System)
		if systemText != "" {
			if preamble != "" {
				systemText = preamble + systemText
			}
			totalChars += len(systemText)
			openaiReq.Messages = append(openaiReq.Messages, openaiMessage{
				Role:    "system",
				Content: systemText,
			})
		}
	} else if preamble != "" {
		// No system prompt from the CLI — inject the preamble as the system message.
		totalChars += len(preamble)
		openaiReq.Messages = append(openaiReq.Messages, openaiMessage{
			Role:    "system",
			Content: preamble,
		})
	}

	for _, msg := range req.Messages {
		translated := translateAnthropicMessage(msg, c)
		for _, tm := range translated {
			totalChars += len(tm.Content)
			if tm.ToolCallID != "" {
				totalChars += len(tm.ToolCallID)
			}
			for _, tc := range tm.ToolCalls {
				totalChars += len(tc.Function.Arguments)
			}
		}
		openaiReq.Messages = append(openaiReq.Messages, translated...)
	}

	if len(req.Tools) > 0 {
		openaiReq.Tools = translateAnthropicTools(req.Tools)
		openaiReq.ToolChoice = translateAnthropicToolChoice(req.ToolChoice)
	} else if preamble != "" {
		// CLI sent no tools (common with Claude CLI in bare mode).
		// Inject default tools so the model can make structured tool calls
		// that the CLI knows how to execute.
		openaiReq.Tools = DefaultInferenceTools
		autoJSON, _ := json.Marshal("auto")
		openaiReq.ToolChoice = autoJSON
	}

	openaiReq.MaxTokens = capMaxTokensForInput(req.MaxTokens, maxContextLen, totalChars)

	out, err = json.Marshal(openaiReq)
	return out, req.Stream, err
}

// translateAnthropicMessage converts a single Anthropic message into one or
// more OpenAI messages. An Anthropic assistant message can contain both text
// and tool_use blocks; a user message can contain tool_result blocks.
// c, when non-nil, caps and spills oversized tool results.
func translateAnthropicMessage(msg anthropicMessage, c *toolResultCompactor) []openaiMessage {
	var str string
	if json.Unmarshal(msg.Content, &str) == nil {
		return []openaiMessage{{Role: msg.Role, Content: str}}
	}

	var blocks []anthropicContentBlockRaw
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return []openaiMessage{{Role: msg.Role, Content: string(msg.Content)}}
	}

	if msg.Role == "assistant" {
		return translateAssistantBlocks(blocks)
	}

	var toolResults []openaiMessage
	var textParts []string

	for _, block := range blocks {
		switch block.Type {
		case "tool_result":
			content := ""
			if block.Content != nil {
				var s string
				if json.Unmarshal(block.Content, &s) == nil {
					content = s
				} else {
					var innerBlocks []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					if json.Unmarshal(block.Content, &innerBlocks) == nil {
						var b strings.Builder
						for _, ib := range innerBlocks {
							if ib.Type == "text" {
								b.WriteString(ib.Text)
							}
						}
						content = b.String()
					} else {
						content = string(block.Content)
					}
				}
			}
			toolResults = append(toolResults, openaiMessage{
				Role:       "tool",
				Content:    c.compact(content),
				ToolCallID: block.ToolUseID,
			})
		case "text":
			if block.Text != "" {
				textParts = append(textParts, block.Text)
			}
		}
	}

	// Tool results first: OpenAI requires the role:"tool" messages directly
	// after the assistant's tool_calls, and a gateway that re-encodes for
	// Anthropic rejects a tool_use not immediately followed by its
	// tool_result. Any text in the same user message follows them.
	msgs := toolResults
	if len(textParts) > 0 {
		msgs = append(msgs, openaiMessage{
			Role:    "user",
			Content: strings.Join(textParts, "\n"),
		})
	}
	return msgs
}

// translateAssistantBlocks converts an assistant message's content blocks
// (text + tool_use) into a single OpenAI assistant message with tool_calls.
func translateAssistantBlocks(blocks []anthropicContentBlockRaw) []openaiMessage {
	var text strings.Builder
	var toolCalls []openaiToolCall

	for _, block := range blocks {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "tool_use":
			args, _ := json.Marshal(block.Input)
			toolCalls = append(toolCalls, openaiToolCall{
				ID:   block.ID,
				Type: "function",
				Function: openaiFunction{
					Name:      block.Name,
					Arguments: string(args),
				},
			})
		}
	}

	msg := openaiMessage{
		Role:    "assistant",
		Content: text.String(),
	}
	if len(toolCalls) > 0 {
		msg.ToolCalls = toolCalls
	}
	return []openaiMessage{msg}
}

// translateAnthropicTools converts Anthropic tool definitions to OpenAI format.
func translateAnthropicTools(tools []anthropicTool) []openaiTool {
	result := make([]openaiTool, 0, len(tools))
	for _, t := range tools {
		result = append(result, openaiTool{
			Type: "function",
			Function: openaiToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}
	return result
}

// translateAnthropicToolChoice maps Anthropic tool_choice to OpenAI format.
// Anthropic: {"type":"auto"}, {"type":"any"}, {"type":"tool","name":"X"}
// OpenAI:    "auto",           "required",    {"type":"function","function":{"name":"X"}}
func translateAnthropicToolChoice(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		autoJSON, _ := json.Marshal("auto")
		return autoJSON
	}

	var choice anthropicToolChoice
	if err := json.Unmarshal(raw, &choice); err != nil {
		autoJSON, _ := json.Marshal("auto")
		return autoJSON
	}

	switch choice.Type {
	case "any":
		result, _ := json.Marshal("required")
		return result
	case "tool":
		result, _ := json.Marshal(openaiToolChoiceNamed{
			Type:     "function",
			Function: openaiToolChoiceFunction{Name: choice.Name},
		})
		return result
	default:
		result, _ := json.Marshal("auto")
		return result
	}
}

// extractOpenAIUsage pulls the prompt/completion token counts from an upstream
// OpenAI (non-streaming) chat completion response body. Returns (0, 0) when no
// usage block is present. Used to attribute inference-agent token consumption
// into the token store.
func extractOpenAIUsage(body []byte) (inputTokens, outputTokens int64) {
	u := extractOpenAIUsageDetailed(body)
	return u.Input, u.Output
}

// extractOpenAIUsageDetailed is extractOpenAIUsage plus the cached part of
// the prompt (usage.prompt_tokens_details.cached_tokens).
func extractOpenAIUsageDetailed(body []byte) gatewayUsage {
	var resp openaiResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
		return gatewayUsage{}
	}
	return gatewayUsage{
		Input:  int64(resp.Usage.PromptTokens),
		Output: int64(resp.Usage.CompletionTokens),
		Cached: int64(resp.Usage.cachedTokens()),
	}
}

// translateOpenAIResponseToAnthropic converts a non-streaming OpenAI Chat
// Completions response into an Anthropic Messages response body.
func translateOpenAIResponseToAnthropic(body []byte, model string) ([]byte, error) {
	msg, err := openAIResponseToAnthropic(body, model)
	if err != nil {
		return nil, err
	}
	return json.Marshal(msg)
}

// openAIResponseToAnthropic converts a non-streaming OpenAI Chat Completions
// response into an Anthropic Messages response.
func openAIResponseToAnthropic(body []byte, model string) (anthropicResponse, error) {
	var resp openaiResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return anthropicResponse{}, fmt.Errorf("unmarshal openai response: %w", err)
	}

	anthropicResp := anthropicResponse{
		ID:    resp.ID,
		Type:  "message",
		Role:  "assistant",
		Model: model,
	}

	if len(resp.Choices) > 0 {
		choice := resp.Choices[0]
		anthropicResp.StopReason = mapFinishReason(choice.FinishReason)

		if choice.Message.Content != "" {
			anthropicResp.Content = append(anthropicResp.Content, anthropicContentBlock{
				Type: "text",
				Text: choice.Message.Content,
			})
		}

		for _, tc := range choice.Message.ToolCalls {
			var input json.RawMessage
			if tc.Function.Arguments != "" {
				input = json.RawMessage(tc.Function.Arguments)
			} else {
				input = json.RawMessage("{}")
			}
			anthropicResp.Content = append(anthropicResp.Content, anthropicContentBlock{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: input,
			})
		}

		if len(anthropicResp.Content) == 0 {
			anthropicResp.Content = []anthropicContentBlock{{Type: "text", Text: ""}}
		}
	} else {
		anthropicResp.StopReason = "end_turn"
		anthropicResp.Content = []anthropicContentBlock{{Type: "text", Text: ""}}
	}

	if resp.Usage != nil {
		anthropicResp.Usage = &anthropicUsage{
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.CompletionTokens,
		}
	} else {
		anthropicResp.Usage = &anthropicUsage{}
	}

	return anthropicResp, nil
}

// translateOpenAISSEToAnthropic reads an OpenAI SSE stream and writes the
// equivalent Anthropic SSE events to the writer. The caller must close the
// reader when done. It returns the token usage reported in the stream's
// terminal usage chunk (present when the outbound request set
// stream_options.include_usage). Returns (0, 0) when the gateway did not emit
// usage.
func translateOpenAISSEToAnthropic(r io.Reader, w io.Writer, model string) (inputTokens, outputTokens int64, err error) {
	u, err := translateOpenAISSEToAnthropicUsage(r, w, model)
	return u.Input, u.Output, err
}

// translateOpenAISSEToAnthropicUsage is translateOpenAISSEToAnthropic that
// also reports the cached part of the prompt from the final usage chunk.
func translateOpenAISSEToAnthropicUsage(r io.Reader, w io.Writer, model string) (gatewayUsage, error) {
	return newAnthropicStream(w, model).relayOpenAISSE(r)
}

type sseToolCallAccumulator struct {
	id         string
	name       string
	blockIndex int
	args       strings.Builder
}

// writeSSE writes one SSE event and flushes it when w can flush, so the CLI
// sees each event (a ping included) as it is written.
func writeSSE(w io.Writer, eventType string, data interface{}) {
	jsonData, _ := json.Marshal(data)
	// Best effort: the client may have disconnected mid-stream; the request
	// was already authorized, so a broken pipe here is not a policy concern.
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, jsonData)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func extractSystemText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, block := range blocks {
			if block.Type == "text" {
				b.WriteString(block.Text)
			}
		}
		return b.String()
	}
	return ""
}

func extractTextFromContent(content json.RawMessage) string {
	var str string
	if json.Unmarshal(content, &str) == nil {
		return str
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) == nil {
		var b strings.Builder
		for _, block := range blocks {
			if block.Type == "text" {
				b.WriteString(block.Text)
			}
		}
		return b.String()
	}
	return string(content)
}

func mapFinishReason(reason string) string {
	switch reason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	default:
		return "end_turn"
	}
}

// --- Request/response types ---

type anthropicRequest struct {
	Model      string             `json:"model"`
	MaxTokens  int                `json:"max_tokens"`
	Messages   []anthropicMessage `json:"messages"`
	System     json.RawMessage    `json:"system,omitempty"`
	Stream     bool               `json:"stream,omitempty"`
	Tools      []anthropicTool    `json:"tools,omitempty"`
	ToolChoice json.RawMessage    `json:"tool_choice,omitempty"`
}

type anthropicToolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// anthropicContentBlockRaw is used to parse content blocks that may contain
// text, tool_use, or tool_result entries.
type anthropicContentBlockRaw struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type anthropicResponse struct {
	ID           string                  `json:"id"`
	Type         string                  `json:"type"`
	Role         string                  `json:"role"`
	Model        string                  `json:"model"`
	Content      []anthropicContentBlock `json:"content"`
	StopReason   string                  `json:"stop_reason"`
	StopSequence *string                 `json:"stop_sequence"`
	Usage        *anthropicUsage         `json:"usage,omitempty"`
}

type anthropicContentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

type anthropicUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type anthropicSSEMessageStart struct {
	Type    string              `json:"type"`
	Message anthropicSSEMessage `json:"message"`
}

type anthropicSSEMessage struct {
	ID      string                  `json:"id"`
	Type    string                  `json:"type"`
	Role    string                  `json:"role"`
	Model   string                  `json:"model"`
	Content []anthropicContentBlock `json:"content"`
	Usage   *anthropicUsage         `json:"usage,omitempty"`
}

type openaiRequest struct {
	Model         string               `json:"model"`
	Messages      []openaiMessage      `json:"messages"`
	MaxTokens     int                  `json:"max_tokens,omitempty"`
	Stream        bool                 `json:"stream,omitempty"`
	StreamOptions *openaiStreamOptions `json:"stream_options,omitempty"`
	Tools         []openaiTool         `json:"tools,omitempty"`
	ToolChoice    json.RawMessage      `json:"tool_choice,omitempty"`
	// ReasoningEffort is the agent's chosen effort; omitted when unset so
	// the gateway keeps its own default (hivecommons/hive#21416).
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// openaiStreamOptions asks the gateway to emit a terminal usage chunk on
// streamed responses. Without include_usage most OpenAI-compatible gateways
// omit token counts from SSE responses, so inference-agent streaming usage
// would be uncountable.
type openaiStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openaiToolChoiceNamed struct {
	Type     string                   `json:"type"`
	Function openaiToolChoiceFunction `json:"function"`
}

type openaiToolChoiceFunction struct {
	Name string `json:"name"`
}

type openaiTool struct {
	Type     string             `json:"type"`
	Function openaiToolFunction `json:"function"`
}

type openaiToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type openaiMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []openaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openaiToolCall struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Function openaiFunction `json:"function"`
}

type openaiFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openaiResponse struct {
	ID      string `json:"id"`
	Choices []struct {
		Message struct {
			Content   string           `json:"content"`
			ToolCalls []openaiToolCall `json:"tool_calls,omitempty"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openaiUsage `json:"usage,omitempty"`
}

type openaiUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// PromptTokensDetails.CachedTokens is the part of PromptTokens served
	// from the provider's prompt cache (OpenAI, OpenRouter, LiteLLM, vLLM
	// with prefix caching). It bills at the cache-read rate.
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

// cachedTokens is the cached part of the prompt, 0 when not reported.
func (u *openaiUsage) cachedTokens() int {
	if u == nil || u.PromptTokensDetails == nil {
		return 0
	}
	return u.PromptTokensDetails.CachedTokens
}

// gatewayUsage is one upstream response's token usage on the gateway path.
// Input is the FULL prompt as the gateway reports it (prompt_tokens); Cached
// is the part of it read from the prompt cache.
type gatewayUsage struct {
	Input, Output, Cached int64
}

type openaiSSEChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			// ReasoningContent is the model's reasoning as vLLM, SGLang and
			// LiteLLM stream it; the translator forwards it as a thinking block.
			ReasoningContent string              `json:"reasoning_content"`
			ToolCalls        []openaiSSEToolCall `json:"tool_calls,omitempty"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openaiUsage `json:"usage,omitempty"`
}

type openaiSSEToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}
