package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/common"
)

const (
	codexDefaultModel        = "gpt-5.3-codex"
	codexDefaultInstructions = "You are Codex, a coding assistant."
)

type CodexProvider struct {
	client          *openai.Client
	accountID       string
	tokenSource     func() (string, string, error)
	enableWebSearch bool
}

const defaultCodexInstructions = "You are Codex, a coding assistant."

func NewCodexProvider(token, accountID string) *CodexProvider {
	opts := []option.RequestOption{
		option.WithBaseURL("https://chatgpt.com/backend-api/codex"),
		option.WithAPIKey(token),
		option.WithHeader("originator", "codex_cli_rs"),
		option.WithHeader("OpenAI-Beta", "responses=experimental"),
	}
	if accountID != "" {
		opts = append(opts, option.WithHeader("Chatgpt-Account-Id", accountID))
	}
	client := openai.NewClient(opts...)
	return &CodexProvider{
		client:          &client,
		accountID:       accountID,
		enableWebSearch: true,
	}
}

func NewCodexProviderWithTokenSource(
	token, accountID string, tokenSource func() (string, string, error),
) *CodexProvider {
	p := NewCodexProvider(token, accountID)
	p.tokenSource = tokenSource
	return p
}

func (p *CodexProvider) Chat(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string, options map[string]any,
) (*LLMResponse, error) {
	// The callers decide what is tried again (NextTry). The SDK would send a call that hit
	// the usage limit twice more.
	opts := []option.RequestOption{option.WithMaxRetries(0)}
	accountID := p.accountID
	resolvedModel, fallbackReason := resolveCodexModel(model)
	if fallbackReason != "" {
		logger.WarnCF(
			"provider.codex",
			"Requested model is not compatible with Codex backend, using fallback",
			map[string]any{
				"requested_model": model,
				"resolved_model":  resolvedModel,
				"reason":          fallbackReason,
			},
		)
	}
	if p.tokenSource != nil {
		tok, accID, err := p.tokenSource()
		if err != nil {
			return nil, fmt.Errorf("refreshing token: %w", err)
		}
		opts = append(opts, option.WithAPIKey(tok))
		if accID != "" {
			accountID = accID
		}
	}
	if accountID != "" {
		opts = append(opts, option.WithHeader("Chatgpt-Account-Id", accountID))
	} else {
		logger.WarnCF(
			"provider.codex",
			"No account id found for Codex request; backend may reject with 400",
			map[string]any{
				"requested_model": model,
				"resolved_model":  resolvedModel,
			},
		)
	}

	params := buildCodexParams(messages, tools, resolvedModel, options, p.enableWebSearch)

	stream := p.client.Responses.NewStreaming(ctx, params, opts...)
	defer stream.Close()

	var resp *responses.Response
	var streamedContent strings.Builder
	var streamedToolCalls []ToolCall
	streamedToolCallIDs := make(map[string]struct{})
	var searches codexSearches
	var links codexCitations
	var errorEvent *responses.ResponseStreamEventUnion
	for stream.Next() {
		evt := stream.Current()
		switch evt.Type {
		case "response.output_text.delta":
			streamedContent.WriteString(evt.Delta)
		case "response.output_text.done":
			if streamedContent.Len() == 0 && evt.Text != "" {
				streamedContent.WriteString(evt.Text)
			}
		case "response.output_item.done":
			if evt.Item.Type == "message" && streamedContent.Len() == 0 {
				streamedContent.WriteString(codexMessageContent(evt.Item.Content))
			}
			if evt.Item.Type == "function_call" {
				if tc, ok := codexToolCallFromParts(evt.Item.CallID, evt.Item.Name, codexArgumentsString(evt.Item.Arguments)); ok {
					streamedToolCalls = appendUniqueCodexToolCall(streamedToolCalls, streamedToolCallIDs, tc)
				}
			}
			searches.addItem(evt.Item)
			links.addItem(evt.Item)
		case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
			searches.add(evt.ItemID, NativeSearch{})
		case "response.completed", "response.failed", "response.incomplete":
			evtResp := evt.Response
			if evtResp.ID != "" {
				evtRespCopy := evtResp
				resp = &evtRespCopy
			}
		case "error": // the SDK ends the stream only on an event with an "error" field
			errorEvent = &evt
		}
	}
	err := stream.Err()
	if err != nil {
		fields := map[string]any{
			"requested_model":    model,
			"resolved_model":     resolvedModel,
			"messages_count":     len(messages),
			"tools_count":        len(tools),
			"account_id_present": accountID != "",
			"error":              err.Error(),
		}
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			fields["status_code"] = apiErr.StatusCode
			fields["api_type"] = apiErr.Type
			fields["api_code"] = apiErr.Code
			fields["api_param"] = apiErr.Param
			fields["api_message"] = apiErr.Message
			if apiErr.StatusCode == 400 {
				fields["hint"] = fmt.Sprintf(
					"model %q may not be supported by the Codex backend; try %q or a model ending in -codex",
					resolvedModel,
					codexDefaultModel,
				)
			}
			if apiErr.Response != nil {
				fields["request_id"] = apiErr.Response.Header.Get("x-request-id")
			}
		}
		logger.ErrorCF("provider.codex", "Codex API call failed", fields)
		return nil, fmt.Errorf("codex API call: %w%s", err, codexErrorDetail(apiErr))
	}
	failed, code, message := false, "", ""
	switch {
	case resp != nil && resp.Status == responses.ResponseStatusFailed:
		failed, code, message = true, string(resp.Error.Code), resp.Error.Message
	case resp == nil && errorEvent != nil:
		failed, code, message = true, errorEvent.Code, errorEvent.Message
	}
	if failed {
		logger.ErrorCF("provider.codex", "Codex response failed", map[string]any{
			"requested_model": model, "resolved_model": resolvedModel, "api_code": code, "api_message": message,
		})
		return nil, fmt.Errorf("codex API call: the response failed (%s): %s", code, message)
	}
	if resp == nil {
		fields := map[string]any{
			"requested_model":    model,
			"resolved_model":     resolvedModel,
			"messages_count":     len(messages),
			"tools_count":        len(tools),
			"account_id_present": accountID != "",
		}
		logger.ErrorCF("provider.codex", "Codex stream ended without completed response event", fields)
		return nil, fmt.Errorf("codex API call: stream ended without completed response")
	}

	parsed := parseCodexResponse(resp)
	if streamedContent.Len() > 0 {
		parsed.Content = streamedContent.String()
	}
	if len(streamedToolCalls) > 0 {
		parsed.ToolCalls = streamedToolCalls
		parsed.FinishReason = "tool_calls"
	}
	for _, item := range resp.Output {
		searches.addItem(item)
		links.addItem(item)
	}
	parsed.NativeSearches, parsed.Citations = searches.list, links.all()
	return parsed, nil
}

// HasNativeSearch reports whether the provider asks the backend for its web search when a
// call may use it (see NativeSearcher).
func (p *CodexProvider) HasNativeSearch() bool { return p.enableWebSearch }

// codexCitations collects the addresses the API itself names: what the answer cites
// (url_citation annotations), then what the search lists as its sources.
type codexCitations struct{ cited, sources []string }

func (c *codexCitations) addItem(item responses.ResponseOutputItemUnion) {
	switch item.Type {
	case "message":
		for _, part := range item.Content {
			for _, a := range part.Annotations {
				if a.Type == "url_citation" {
					c.cited = append(c.cited, a.URL)
				}
			}
		}
	case "web_search_call":
		for _, s := range item.AsWebSearchCall().Action.Sources {
			c.sources = append(c.sources, s.URL)
		}
	}
}

// all is every address once. The mark OpenAI adds to a cited address (utm_source=openai) is
// taken off: with it the same page would count as another one.
func (c *codexCitations) all() []string {
	var out []string
	for _, u := range append(c.cited, c.sources...) {
		for _, sep := range []string{"?", "&"} {
			u = strings.TrimSuffix(u, sep+"utm_source=openai")
		}
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// codexSearches collects the backend's own web searches of one response. The same search
// can be reported by progress events, by a stream item and in the completed response, so
// it is kept once per id, with the fullest report.
type codexSearches struct {
	list []NativeSearch
	byID map[string]int
}

func (c *codexSearches) addItem(item responses.ResponseOutputItemUnion) {
	if item.Type != "web_search_call" {
		return
	}
	a := item.AsWebSearchCall().Action
	s := NativeSearch{Action: a.Type, Query: a.Query, URL: a.URL}
	switch {
	case a.Type == "find_in_page":
		s.Query = a.Pattern
	case len(a.Queries) > 0:
		s.Query = strings.Join(a.Queries, "; ")
	}
	c.add(item.ID, s)
}

func (c *codexSearches) add(id string, s NativeSearch) {
	if id == "" {
		id = s.Action + "\n" + s.Query + "\n" + s.URL
	}
	if i, seen := c.byID[id]; seen {
		if c.list[i] == (NativeSearch{}) {
			c.list[i] = s
		}
		return
	}
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	c.byID[id] = len(c.list)
	c.list = append(c.list, s)
}

func appendUniqueCodexToolCall(toolCalls []ToolCall, seen map[string]struct{}, tc ToolCall) []ToolCall {
	key := tc.ID
	if key == "" {
		key = tc.Name
	}
	if _, ok := seen[key]; ok {
		return toolCalls
	}
	seen[key] = struct{}{}
	return append(toolCalls, tc)
}

// codexErrorDetail is what the SDK leaves out of its error text and ClassifyError reads: the
// kind of failure, its message and when to come back. "" for an error that is not the API's.
func codexErrorDetail(e *openai.Error) string {
	if e == nil {
		return ""
	}
	detail := fmt.Sprintf(" (%s %s: %s)", e.Type, e.Code, e.Message)
	if e.Response != nil {
		detail += common.RetryAfterSuffix(e.Response.Header.Get("Retry-After"))
	}
	return detail
}

func (p *CodexProvider) GetDefaultModel() string {
	return codexDefaultModel
}

func resolveCodexModel(model string) (string, string) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return codexDefaultModel, "empty model"
	}

	if after, ok := strings.CutPrefix(m, "openai/"); ok {
		m = after
	} else if strings.Contains(m, "/") {
		return codexDefaultModel, "non-openai model namespace"
	}

	unsupportedPrefixes := []string{
		"glm",
		"claude",
		"anthropic",
		"gemini",
		"google",
		"moonshot",
		"kimi",
		"qwen",
		"deepseek",
		"llama",
		"meta-llama",
		"mistral",
		"grok",
		"xai",
		"zhipu",
	}
	for _, prefix := range unsupportedPrefixes {
		if strings.HasPrefix(m, prefix) {
			return codexDefaultModel, "unsupported model prefix"
		}
	}

	if strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") {
		return m, ""
	}

	return codexDefaultModel, "unsupported model family"
}

func buildCodexParams(
	messages []Message, tools []ToolDefinition, model string, options map[string]any, enableWebSearch bool,
) responses.ResponseNewParams {
	var inputItems responses.ResponseInputParam
	var instructions string

	for _, msg := range messages {
		switch msg.Role {
		case "system":
			// Use the full concatenated system prompt (static + dynamic + summary)
			// as instructions. This keeps behavior consistent with Anthropic and
			// OpenAI-compat adapters where the complete system context lives in
			// one place. Prefix caching is handled by prompt_cache_key below,
			// not by splitting content across instructions vs input messages.
			instructions = msg.Content
		case "user":
			if msg.ToolCallID != "" {
				inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
					OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
						CallID: openai.Opt(msg.ToolCallID),
						Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{
							OfString: openai.Opt(msg.Content),
						},
					},
				})
			} else {
				inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
					OfMessage: &responses.EasyInputMessageParam{
						Role:    responses.EasyInputMessageRoleUser,
						Content: responses.EasyInputMessageContentUnionParam{OfString: openai.Opt(msg.Content)},
					},
				})
			}
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				if msg.Content != "" {
					inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
						OfMessage: &responses.EasyInputMessageParam{
							Role:    responses.EasyInputMessageRoleAssistant,
							Content: responses.EasyInputMessageContentUnionParam{OfString: openai.Opt(msg.Content)},
						},
					})
				}
				for _, tc := range msg.ToolCalls {
					name, args, ok := resolveCodexToolCall(tc)
					if !ok {
						logger.WarnCF("provider.codex", "Skipping invalid tool call in history", map[string]any{
							"call_id": tc.ID,
						})
						continue
					}
					inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
						OfFunctionCall: &responses.ResponseFunctionToolCallParam{
							CallID:    tc.ID,
							Name:      name,
							Arguments: args,
						},
					})
				}
			} else {
				inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
					OfMessage: &responses.EasyInputMessageParam{
						Role:    responses.EasyInputMessageRoleAssistant,
						Content: responses.EasyInputMessageContentUnionParam{OfString: openai.Opt(msg.Content)},
					},
				})
			}
		case "tool":
			inputItems = append(inputItems, responses.ResponseInputItemUnionParam{
				OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
					CallID: openai.Opt(msg.ToolCallID),
					Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{
						OfString: openai.Opt(msg.Content),
					},
				},
			})
		}
	}

	params := responses.ResponseNewParams{
		Model: model,
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: inputItems,
		},
		Instructions: openai.Opt(instructions),
		Store:        openai.Opt(false),
	}

	if instructions != "" {
		params.Instructions = openai.Opt(instructions)
	} else {
		// ChatGPT Codex backend requires instructions to be present.
		params.Instructions = openai.Opt(defaultCodexInstructions)
	}

	// Prompt caching: pass a stable cache key so OpenAI can bucket requests
	// and reuse prefix KV cache across calls with the same key.
	// See: https://platform.openai.com/docs/guides/prompt-caching
	if cacheKey, ok := options["prompt_cache_key"].(string); ok && cacheKey != "" {
		params.PromptCacheKey = openai.Opt(cacheKey)
	}

	if nativeSearch := enableWebSearch && WantsNativeSearch(tools, options); nativeSearch || len(tools) > 0 {
		params.Tools = translateToolsForCodex(tools, nativeSearch)
	}

	return params
}

// codexWebSearchFunction is what our web_search function is called on the wire: the
// backend has a tool of its own named web_search. codexWireName and codexLocalName are the
// only places that know, so the rest of the program sees web_search alone.
const codexWebSearchFunction = "khunquant_web_search"

func codexWireName(name string) string {
	if strings.EqualFold(name, WebSearchFunction) {
		return codexWebSearchFunction
	}
	return name
}

func codexLocalName(name string) string {
	if name == codexWebSearchFunction {
		return WebSearchFunction
	}
	return name
}

func resolveCodexToolCall(tc ToolCall) (name string, arguments string, ok bool) {
	name = tc.Name
	if name == "" && tc.Function != nil {
		name = tc.Function.Name
	}
	name = codexWireName(name)
	if name == "" {
		return "", "", false
	}

	if len(tc.Arguments) > 0 {
		argsJSON, err := json.Marshal(tc.Arguments)
		if err != nil {
			return "", "", false
		}
		return name, string(argsJSON), true
	}

	if tc.Function != nil && tc.Function.Arguments != "" {
		return name, tc.Function.Arguments, true
	}

	return name, "{}", true
}

// translateToolsForCodex converts the tools; with nativeSearch the backend's own web
// search takes the place of our web_search function.
func translateToolsForCodex(tools []ToolDefinition, nativeSearch bool) []responses.ToolUnionParam {
	result := make([]responses.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		if t.Type != "function" {
			continue
		}
		if nativeSearch && isWebSearchFunction(t) {
			continue
		}
		ft := responses.FunctionToolParam{
			Name:       codexWireName(t.Function.Name),
			Parameters: t.Function.Parameters,
			Strict:     openai.Opt(false),
		}
		if t.Function.Description != "" {
			ft.Description = openai.Opt(t.Function.Description)
		}
		result = append(result, responses.ToolUnionParam{OfFunction: &ft})
	}
	if nativeSearch {
		result = append(result, responses.ToolParamOfWebSearch(responses.WebSearchToolTypeWebSearch))
	}
	return result
}

func parseCodexResponse(resp *responses.Response) *LLMResponse {
	var content strings.Builder
	var toolCalls []ToolCall

	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				if c.Type == "output_text" {
					content.WriteString(c.Text)
				}
			}
		case "function_call":
			if tc, ok := codexToolCallFromParts(item.CallID, item.Name, codexArgumentsString(item.Arguments)); ok {
				toolCalls = append(toolCalls, tc)
			}
		}
	}

	finishReason := "stop"
	if len(toolCalls) > 0 {
		finishReason = "tool_calls"
	}
	if resp.Status == "incomplete" {
		finishReason = "length"
	}

	var usage *UsageInfo
	if resp.Usage.TotalTokens > 0 {
		usage = &UsageInfo{
			PromptTokens:     int(resp.Usage.InputTokens),
			CompletionTokens: int(resp.Usage.OutputTokens),
			TotalTokens:      int(resp.Usage.TotalTokens),
		}
	}

	return &LLMResponse{
		Content:      content.String(),
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
		Usage:        usage,
	}
}

func codexMessageContent(parts []responses.ResponseOutputMessageContentUnion) string {
	var content strings.Builder
	for _, c := range parts {
		if c.Type == "output_text" {
			content.WriteString(c.Text)
		}
	}
	return content.String()
}

func codexArgumentsString(arguments responses.ResponseOutputItemUnionArguments) string {
	if arguments.JSON.OfString.Valid() {
		return arguments.OfString
	}
	if arguments.JSON.OfResponseToolSearchCallArguments.Valid() {
		data, err := json.Marshal(arguments.OfResponseToolSearchCallArguments)
		if err == nil {
			return string(data)
		}
	}
	return ""
}

func codexToolCallFromParts(callID, name, arguments string) (ToolCall, bool) {
	name = codexLocalName(name)
	if name == "" {
		return ToolCall{}, false
	}
	if callID == "" {
		callID = name
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		args = map[string]any{"raw": arguments}
	}
	return ToolCall{
		ID:        callID,
		Name:      name,
		Arguments: args,
	}, true
}

func createCodexTokenSource() func() (string, string, error) {
	return func() (string, string, error) {
		cred, err := auth.GetCredential("openai")
		if err != nil {
			return "", "", fmt.Errorf("loading auth credentials: %w", err)
		}
		if cred == nil {
			return "", "", fmt.Errorf("no credentials for openai. Run: khunquant auth login --provider openai")
		}

		if cred.AuthMethod == "oauth" && cred.NeedsRefresh() && cred.RefreshToken != "" {
			oauthCfg := auth.OpenAIOAuthConfig()
			refreshed, err := auth.RefreshAccessToken(cred, oauthCfg)
			if err != nil {
				return "", "", fmt.Errorf("refreshing token: %w", err)
			}
			if refreshed.AccountID == "" {
				refreshed.AccountID = cred.AccountID
			}
			if err := auth.SetCredential("openai", refreshed); err != nil {
				return "", "", fmt.Errorf("saving refreshed token: %w", err)
			}
			return refreshed.AccessToken, refreshed.AccountID, nil
		}

		return cred.AccessToken, cred.AccountID, nil
	}
}
