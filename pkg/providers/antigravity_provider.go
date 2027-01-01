package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/common"
)

const (
	// antigravityBaseURL is the legacy/generic Cloud Code Assist host. It still
	// serves loadCodeAssist and fetchAvailableModels correctly, but as of
	// 2026-08-13 its streamGenerateContent endpoint returns a permanent
	// 429 RESOURCE_EXHAUSTED for Antigravity (free-tier) accounts regardless of
	// model, requestType, or credentials used — confirmed by replaying the same
	// OAuth token against both hosts. The real Antigravity CLI (`agy`) never
	// calls this host for generation; see antigravityGenerateBaseURL.
	antigravityBaseURL = "https://cloudcode-pa.googleapis.com"
	// antigravityGenerateBaseURL is the host the real Antigravity CLI uses for
	// streamGenerateContent (captured from its own request log). Antigravity
	// generation requests MUST use this host — cloudcode-pa.googleapis.com
	// silently routes them into an exhausted/legacy quota bucket instead of
	// erroring with an invalid-host response, so the failure looks like
	// account quota exhaustion when it is actually just the wrong endpoint.
	antigravityGenerateBaseURL = "https://daily-cloudcode-pa.googleapis.com"
	antigravityDefaultModel    = config.DefaultAntigravityModelName
	antigravityUserAgent       = "antigravity"
	antigravityXGoogClient     = "google-cloud-sdk vscode_cloudshelleditor/0.1"
	// antigravityCLIVersion and antigravityHTTPUserAgent match the User-Agent sent
	// by the official Antigravity CLI (`agy`). Google's Cloud Code Assist backend
	// gates client versions AND model availability based on this User-Agent:
	// sending an older "antigravity/2.x" header causes streamGenerateContent to
	// return 404 NOT_FOUND for newer models and omits them from
	// fetchAvailableModels.
	antigravityCLIVersion    = "1.4.2"
	antigravityHTTPUserAgent = "antigravity/cli/" + antigravityCLIVersion + " (aidev_client; os_type=darwin; arch=arm64; cl=1001591392; auth_method=consumer)"
)

// AntigravityProvider implements LLMProvider using Google's Cloud Code Assist (Antigravity) API.
// This provider authenticates via Google OAuth and provides access to models like Claude and Gemini
// through Google's infrastructure.
type AntigravityProvider struct {
	tokenSource func() (string, string, error) // Returns (accessToken, projectID, error)
	httpClient  *http.Client
	baseURL     string // host used for streamGenerateContent
}

// NewAntigravityProvider creates a new Antigravity provider using stored auth credentials.
func NewAntigravityProvider() *AntigravityProvider {
	return &AntigravityProvider{
		tokenSource: createGoogleCodeAssistTokenSource("google-antigravity", auth.GoogleAntigravityOAuthConfig),
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
		baseURL: antigravityGenerateBaseURL,
	}
}

// NewGeminiCodeAssistProvider creates a provider using Gemini CLI / Gemini Code Assist credentials.
func NewGeminiCodeAssistProvider() *AntigravityProvider {
	return &AntigravityProvider{
		tokenSource: createGoogleCodeAssistTokenSource("google-gemini", auth.GoogleGeminiOAuthConfig),
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
		baseURL: antigravityBaseURL,
	}
}

// Chat implements LLMProvider.Chat using the Cloud Code Assist v1internal API.
// The v1internal endpoint wraps the standard Gemini request in an envelope with
// project, model, request, requestType, userAgent, and requestId fields.
func (p *AntigravityProvider) Chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	accessToken, projectID, err := p.tokenSource()
	if err != nil {
		return nil, fmt.Errorf("antigravity auth: %w", err)
	}

	if model == "" || model == "antigravity" || model == "google-antigravity" || model == "gemini-code-assist" || model == "google-gemini" {
		model = antigravityDefaultModel
	}
	// Strip provider prefixes if present
	model = strings.TrimPrefix(model, "google-antigravity/")
	model = strings.TrimPrefix(model, "antigravity/")
	model = strings.TrimPrefix(model, "gemini-code-assist/")
	model = strings.TrimPrefix(model, "google-gemini/")

	logger.DebugCF("provider.antigravity", "Starting chat", map[string]any{
		"model":     model,
		"project":   projectID,
		"requestId": fmt.Sprintf("agent-%d-%s", time.Now().UnixMilli(), randomString(9)),
	})

	// Build the inner Gemini-format request
	innerRequest := p.buildRequest(messages, tools, model, options)
	if !IsSearchCall(tools, options) {
		return p.generate(ctx, accessToken, projectID, model, antigravityAgentRequest, innerRequest)
	}
	model = geminiSearchModel(model)
	innerRequest.searchTheWeb()
	resp, err := p.generate(ctx, accessToken, projectID, model, antigravitySearchRequest, innerRequest)
	if errors.Is(err, ErrSearchToolRefused) {
		// The two request types are what clients of this unpublished API are seen to send
		// with a search. Only when it takes neither does it refuse the tool.
		resp, err = p.generate(ctx, accessToken, projectID, model, antigravityAgentRequest, innerRequest)
	}
	return resp, err
}

// The requestType of the envelope.
const (
	antigravityAgentRequest  = "agent"
	antigravitySearchRequest = "web_search"
)

// generate sends one request and reads its answer.
func (p *AntigravityProvider) generate(
	ctx context.Context,
	accessToken, projectID, model, requestType string,
	innerRequest antigravityRequest,
) (*LLMResponse, error) {
	// Wrap in v1internal envelope (matches pi-ai SDK format)
	envelope := map[string]any{
		"project":     projectID,
		"model":       model,
		"request":     innerRequest,
		"requestType": requestType,
		"userAgent":   antigravityUserAgent,
		"requestId":   fmt.Sprintf("agent-%d-%s", time.Now().UnixMilli(), randomString(9)),
	}

	bodyBytes, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}

	// Build API URL — uses Cloud Code Assist v1internal streaming endpoint
	apiURL := fmt.Sprintf("%s/v1internal:streamGenerateContent?alt=sse", p.baseURL)

	req, err := http.NewRequestWithContext(ctx, "POST", apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	// Headers matching the pi-ai SDK antigravity format
	clientMetadata, _ := json.Marshal(map[string]string{
		"ideType":    "IDE_UNSPECIFIED",
		"platform":   "PLATFORM_UNSPECIFIED",
		"pluginType": "GEMINI",
	})
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", antigravityHTTPUserAgent)
	req.Header.Set("X-Goog-Api-Client", antigravityXGoogClient)
	req.Header.Set("Client-Metadata", string(clientMetadata))

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("antigravity API call: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if innerRequest.searches() && searchToolRefused(resp.StatusCode, string(respBody)) {
		return nil, fmt.Errorf("%w: %w", ErrSearchToolRefused, p.parseAntigravityError(resp.StatusCode, respBody))
	}
	if resp.StatusCode != http.StatusOK {
		logger.ErrorCF("provider.antigravity", "API call failed", map[string]any{
			"status_code": resp.StatusCode,
			"response":    string(respBody),
			"model":       model,
		})

		return nil, fmt.Errorf("%w%s", p.parseAntigravityError(resp.StatusCode, respBody),
			common.RetryAfterSuffix(resp.Header.Get("Retry-After")))
	}

	// Response is always SSE from streamGenerateContent — each line is "data: {...}"
	// with a "response" wrapper containing the standard Gemini response
	return p.parseSSEResponse(string(respBody))
}

// GetDefaultModel returns the default model identifier.
func (p *AntigravityProvider) GetDefaultModel() string {
	return antigravityDefaultModel
}

// HasNativeSearch reports that the login can search the web with Google (NativeSearcher).
func (p *AntigravityProvider) HasNativeSearch() bool { return true }

// SearchesApart reports that the search cannot stand beside function declarations in one
// request to this backend (SeparateSearcher).
func (p *AntigravityProvider) SearchesApart() bool { return true }

// geminiSearchModel is the model a search call runs on: the given one, or the default
// Gemini model of the same login when that is none of Google's. Antigravity serves Claude
// and GPT-OSS models too, and Google's search is a tool of Gemini.
func geminiSearchModel(model string) string {
	if strings.HasPrefix(strings.ToLower(model), "gemini") {
		return model
	}
	return antigravityDefaultModel
}

// searchTheWeb makes the request a search call: Google's search is its one tool, and it has
// room for the thoughts before the answer.
func (r *antigravityRequest) searchTheWeb() {
	r.Tools = []antigravityTool{{GoogleSearch: &struct{}{}}}
	if r.Config == nil {
		r.Config = &antigravityGenConfig{}
	}
	r.Config.MaxOutputTokens = max(r.Config.MaxOutputTokens, searchCallMinTokens)
}

func (r *antigravityRequest) searches() bool {
	return len(r.Tools) == 1 && r.Tools[0].GoogleSearch != nil
}

// --- Request building ---

type antigravityRequest struct {
	Contents     []antigravityContent     `json:"contents"`
	Tools        []antigravityTool        `json:"tools,omitempty"`
	SystemPrompt *antigravitySystemPrompt `json:"systemInstruction,omitempty"`
	Config       *antigravityGenConfig    `json:"generationConfig,omitempty"`
}

type antigravityContent struct {
	Role  string            `json:"role"`
	Parts []antigravityPart `json:"parts"`
}

type antigravityPart struct {
	Text                  string                       `json:"text,omitempty"`
	ThoughtSignature      string                       `json:"thoughtSignature,omitempty"`
	ThoughtSignatureSnake string                       `json:"thought_signature,omitempty"`
	FunctionCall          *antigravityFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse      *antigravityFunctionResponse `json:"functionResponse,omitempty"`
}

type antigravityFunctionCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type antigravityFunctionResponse struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type antigravityTool struct {
	FunctionDeclarations []antigravityFuncDecl `json:"functionDeclarations,omitempty"`
	GoogleSearch         *struct{}             `json:"googleSearch,omitempty"`
}

type antigravityFuncDecl struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

type antigravitySystemPrompt struct {
	Parts []antigravityPart `json:"parts"`
}

type antigravityGenConfig struct {
	MaxOutputTokens int     `json:"maxOutputTokens,omitempty"`
	Temperature     float64 `json:"temperature,omitempty"`
}

func (p *AntigravityProvider) buildRequest(
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) antigravityRequest {
	req := antigravityRequest{}
	toolCallNames := make(map[string]string)

	// Build contents from messages
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			req.SystemPrompt = &antigravitySystemPrompt{
				Parts: []antigravityPart{{Text: msg.Content}},
			}
		case "user":
			if msg.ToolCallID != "" {
				toolName := resolveToolResponseName(msg.ToolCallID, toolCallNames)
				// Tool result
				req.Contents = append(req.Contents, antigravityContent{
					Role: "user",
					Parts: []antigravityPart{{
						FunctionResponse: &antigravityFunctionResponse{
							Name: toolName,
							Response: map[string]any{
								"result": msg.Content,
							},
						},
					}},
				})
			} else {
				req.Contents = append(req.Contents, antigravityContent{
					Role:  "user",
					Parts: []antigravityPart{{Text: msg.Content}},
				})
			}
		case "assistant":
			content := antigravityContent{
				Role: "model",
			}
			if msg.Content != "" {
				content.Parts = append(content.Parts, antigravityPart{Text: msg.Content})
			}
			for _, tc := range msg.ToolCalls {
				toolName, toolArgs, thoughtSignature := normalizeStoredToolCall(tc)
				if toolName == "" {
					logger.WarnCF(
						"provider.antigravity",
						"Skipping tool call with empty name in history",
						map[string]any{
							"tool_call_id": tc.ID,
						},
					)
					continue
				}
				if tc.ID != "" {
					toolCallNames[tc.ID] = toolName
				}
				content.Parts = append(content.Parts, antigravityPart{
					ThoughtSignature:      thoughtSignature,
					ThoughtSignatureSnake: thoughtSignature,
					FunctionCall: &antigravityFunctionCall{
						Name: toolName,
						Args: toolArgs,
					},
				})
			}
			if len(content.Parts) > 0 {
				req.Contents = append(req.Contents, content)
			}
		case "tool":
			toolName := resolveToolResponseName(msg.ToolCallID, toolCallNames)
			req.Contents = append(req.Contents, antigravityContent{
				Role: "user",
				Parts: []antigravityPart{{
					FunctionResponse: &antigravityFunctionResponse{
						Name: toolName,
						Response: map[string]any{
							"result": msg.Content,
						},
					},
				}},
			})
		}
	}

	// Build tools (sanitize schemas for Gemini compatibility)
	if len(tools) > 0 {
		var funcDecls []antigravityFuncDecl
		for _, t := range tools {
			if t.Type != "function" {
				continue
			}
			params := sanitizeSchemaForGemini(t.Function.Parameters)
			funcDecls = append(funcDecls, antigravityFuncDecl{
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Parameters:  params,
			})
		}
		if len(funcDecls) > 0 {
			req.Tools = []antigravityTool{{FunctionDeclarations: funcDecls}}
		}
	}

	// Generation config
	config := &antigravityGenConfig{}
	if val, ok := options["max_tokens"]; ok {
		if maxTokens, ok := val.(int); ok && maxTokens > 0 {
			config.MaxOutputTokens = maxTokens
		} else if maxTokens, ok := val.(float64); ok && maxTokens > 0 {
			config.MaxOutputTokens = int(maxTokens)
		}
	}
	if temp, ok := options["temperature"].(float64); ok {
		config.Temperature = temp
	}
	if config.MaxOutputTokens > 0 || config.Temperature > 0 {
		req.Config = config
	}

	return req
}

func normalizeStoredToolCall(tc ToolCall) (string, map[string]any, string) {
	name := tc.Name
	args := tc.Arguments
	thoughtSignature := ""

	if name == "" && tc.Function != nil {
		name = tc.Function.Name
		thoughtSignature = tc.Function.ThoughtSignature
	} else if tc.Function != nil {
		thoughtSignature = tc.Function.ThoughtSignature
	}

	if args == nil {
		args = map[string]any{}
	}

	if len(args) == 0 && tc.Function != nil && tc.Function.Arguments != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &parsed); err == nil && parsed != nil {
			args = parsed
		}
	}

	return name, args, thoughtSignature
}

func resolveToolResponseName(toolCallID string, toolCallNames map[string]string) string {
	if toolCallID == "" {
		return ""
	}

	if name, ok := toolCallNames[toolCallID]; ok && name != "" {
		return name
	}

	return inferToolNameFromCallID(toolCallID)
}

func inferToolNameFromCallID(toolCallID string) string {
	if !strings.HasPrefix(toolCallID, "call_") {
		return toolCallID
	}

	rest := strings.TrimPrefix(toolCallID, "call_")
	if idx := strings.LastIndex(rest, "_"); idx > 0 {
		candidate := rest[:idx]
		if candidate != "" {
			return candidate
		}
	}

	return toolCallID
}

// --- Response parsing ---

type antigravityJSONResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text                  string                   `json:"text,omitempty"`
				ThoughtSignature      string                   `json:"thoughtSignature,omitempty"`
				ThoughtSignatureSnake string                   `json:"thought_signature,omitempty"`
				FunctionCall          *antigravityFunctionCall `json:"functionCall,omitempty"`
			} `json:"parts"`
			Role string `json:"role"`
		} `json:"content"`
		FinishReason      string           `json:"finishReason"`
		GroundingMetadata geminiGroundings `json:"groundingMetadata"`
	} `json:"candidates"`
	// PromptFeedback is what a refused prompt gets, with no candidate at all.
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

// geminiGroundings is what Google's search reports: the queries it ran, the pages it found,
// and which of them (by index) each part of the answer rests on.
type geminiGroundings struct {
	WebSearchQueries []string `json:"webSearchQueries"`
	GroundingChunks  []struct {
		Web struct {
			URI string `json:"uri"`
		} `json:"web"`
	} `json:"groundingChunks"`
	GroundingSupports []struct {
		GroundingChunkIndices []int `json:"groundingChunkIndices"`
	} `json:"groundingSupports"`
}

// addTo adds one event's metadata to the findings of the response. The events of a stream
// may repeat it.
func (m geminiGroundings) addTo(f *common.WebFindings) {
	for _, q := range m.WebSearchQueries {
		if q != "" && !slices.ContainsFunc(f.Searches, func(s NativeSearch) bool { return s.Query == q }) {
			f.AddSearch(q)
		}
	}
	for _, s := range m.GroundingSupports {
		for _, i := range s.GroundingChunkIndices {
			if i >= 0 && i < len(m.GroundingChunks) {
				f.Cited = append(f.Cited, m.GroundingChunks[i].Web.URI)
			}
		}
	}
	for _, c := range m.GroundingChunks {
		f.Sources = append(f.Sources, c.Web.URI)
	}
}

func (p *AntigravityProvider) parseSSEResponse(body string) (*LLMResponse, error) {
	var contentParts []string
	var toolCalls []ToolCall
	var usage *UsageInfo
	var finishReason string
	var found common.WebFindings
	var refused bool // the stream says why there is no answer

	// Not a bufio.Scanner: it stops, silently, at a line of 64 KB, and one event with the
	// search's rendered widget can be longer.
	for line := range strings.Lines(body) {
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}

		// v1internal SSE wraps the Gemini response in a "response" field
		var sseChunk struct {
			Response antigravityJSONResponse `json:"response"`
			Error    json.RawMessage         `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &sseChunk); err != nil {
			continue
		}
		resp := sseChunk.Response
		refused = refused || sseChunk.Error != nil || resp.PromptFeedback.BlockReason != ""

		for _, candidate := range resp.Candidates {
			for _, part := range candidate.Content.Parts {
				if part.Text != "" {
					contentParts = append(contentParts, part.Text)
				}
				if part.FunctionCall != nil {
					argumentsJSON, _ := json.Marshal(part.FunctionCall.Args)
					toolCalls = append(toolCalls, ToolCall{
						ID:        fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, time.Now().UnixNano()),
						Name:      part.FunctionCall.Name,
						Arguments: part.FunctionCall.Args,
						Function: &FunctionCall{
							Name:      part.FunctionCall.Name,
							Arguments: string(argumentsJSON),
							ThoughtSignature: extractPartThoughtSignature(
								part.ThoughtSignature,
								part.ThoughtSignatureSnake,
							),
						},
					})
				}
			}
			if candidate.FinishReason != "" {
				finishReason = candidate.FinishReason
			}
			candidate.GroundingMetadata.addTo(&found)
		}

		if resp.UsageMetadata.TotalTokenCount > 0 {
			usage = &UsageInfo{
				PromptTokens:     resp.UsageMetadata.PromptTokenCount,
				CompletionTokens: resp.UsageMetadata.CandidatesTokenCount,
				TotalTokens:      resp.UsageMetadata.TotalTokenCount,
			}
		}
	}

	if len(found.Searches) == 0 && len(found.Sources) > 0 {
		found.AddSearch("") // pages, but no word of the query: it searched all the same
	}

	// Cut before it said anything: not one word, call or page to show for it. The same call
	// would be cut again.
	if finishReason == "MAX_TOKENS" && len(contentParts) == 0 && len(toolCalls) == 0 && len(found.Citations()) == 0 {
		return nil, fmt.Errorf("antigravity: %w", ErrAnswerCut)
	}

	if len(contentParts) == 0 && len(toolCalls) == 0 && len(found.Searches) == 0 {
		switch finishReason {
		case "", "STOP", "FINISH_REASON_UNSPECIFIED": // none of these explains it
		default:
			refused = true
		}
		return nil, emptyAnswer(refused)
	}

	mappedFinish := "stop"
	if len(toolCalls) > 0 {
		mappedFinish = "tool_calls"
	}
	if finishReason == "MAX_TOKENS" {
		mappedFinish = "length"
	}

	return &LLMResponse{
		Content:      strings.Join(contentParts, ""),
		ToolCalls:    toolCalls,
		FinishReason: mappedFinish,
		Usage:        usage,

		NativeSearches: found.Searches,
		Citations:      found.Citations(),
	}, nil
}

// ErrAnswerCut is the error of a call whose output cap, thoughts counted, was used up
// before there was anything to show. Its words keep clear of those that mean the prompt was
// too long (contextOverflowPatterns): compressing the history would not help.
var ErrAnswerCut = errors.New("the answer was cut before it began: its output cap was used up")

// emptyAnswer is the error of an HTTP 200 with no text, tool call or search. A stream that
// was simply empty is worth another try; one that says why is not.
func emptyAnswer(refused bool) error {
	err := errors.New("antigravity: model returned an empty response (this model might be invalid or restricted)")
	if refused {
		return err
	}
	return &FailoverError{Reason: FailoverOverloaded, Provider: "antigravity", Momentary: true, Wrapped: err}
}

func extractPartThoughtSignature(thoughtSignature string, thoughtSignatureSnake string) string {
	if thoughtSignature != "" {
		return thoughtSignature
	}
	if thoughtSignatureSnake != "" {
		return thoughtSignatureSnake
	}
	return ""
}

// --- Schema sanitization ---

// Google/Gemini doesn't support many JSON Schema keywords that other providers accept.
var geminiUnsupportedKeywords = map[string]bool{
	"patternProperties":    true,
	"additionalProperties": true,
	"$schema":              true,
	"$id":                  true,
	"$ref":                 true,
	"$defs":                true,
	"definitions":          true,
	"examples":             true,
	"minLength":            true,
	"maxLength":            true,
	"minimum":              true,
	"maximum":              true,
	"multipleOf":           true,
	"pattern":              true,
	"format":               true,
	"minItems":             true,
	"maxItems":             true,
	"uniqueItems":          true,
	"minProperties":        true,
	"maxProperties":        true,
}

func sanitizeSchemaForGemini(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}

	result := make(map[string]any)
	for k, v := range schema {
		if geminiUnsupportedKeywords[k] {
			continue
		}
		// Recursively sanitize nested objects
		switch val := v.(type) {
		case map[string]any:
			result[k] = sanitizeSchemaForGemini(val)
		case []any:
			sanitized := make([]any, len(val))
			for i, item := range val {
				if m, ok := item.(map[string]any); ok {
					sanitized[i] = sanitizeSchemaForGemini(m)
				} else {
					sanitized[i] = item
				}
			}
			result[k] = sanitized
		default:
			result[k] = v
		}
	}

	// Ensure top-level has type: "object" if properties are present
	if _, hasProps := result["properties"]; hasProps {
		if _, hasType := result["type"]; !hasType {
			result["type"] = "object"
		}
	}

	// Gemini rejects required[] entries that don't exist in properties.
	// Tools define required as []string; JSON-round-tripped schemas use []any.
	// Handle both types and filter to only names present in properties.
	if props, ok := result["properties"].(map[string]any); ok {
		var reqNames []string
		switch req := result["required"].(type) {
		case []any:
			for _, r := range req {
				if name, ok := r.(string); ok {
					reqNames = append(reqNames, name)
				}
			}
		case []string:
			reqNames = req
		}
		var filtered []string
		for _, name := range reqNames {
			if _, defined := props[name]; defined {
				filtered = append(filtered, name)
			}
		}
		if len(filtered) > 0 {
			result["required"] = filtered
		} else {
			delete(result, "required")
		}
	} else {
		// No properties but required is set — Gemini will reject it.
		delete(result, "required")
	}

	return result
}

// --- Token source ---

// createGoogleCodeAssistTokenSource builds a token source for any Google Cloud Code Assist credential.
// credKey is the auth store key (e.g. "google-antigravity" or "google-gemini").
// oauthCfgFn supplies the matching OAuthProviderConfig for token refresh.
func createGoogleCodeAssistTokenSource(credKey string, oauthCfgFn func() auth.OAuthProviderConfig) func() (string, string, error) {
	return func() (string, string, error) {
		cred, err := auth.GetCredential(credKey)
		if err != nil {
			return "", "", fmt.Errorf("loading auth credentials: %w", err)
		}
		if cred == nil {
			return "", "", fmt.Errorf(
				"no credentials for %s. Run: khunquant auth login --provider %s",
				credKey, credKey,
			)
		}

		// Refresh if needed
		if cred.NeedsRefresh() && cred.RefreshToken != "" {
			refreshed, err := auth.RefreshAccessToken(cred, oauthCfgFn())
			if err != nil {
				return "", "", fmt.Errorf("refreshing token: %w", err)
			}
			refreshed.Email = cred.Email
			if refreshed.ProjectID == "" {
				refreshed.ProjectID = cred.ProjectID
			}
			if err := auth.SetCredential(credKey, refreshed); err != nil {
				return "", "", fmt.Errorf("saving refreshed token: %w", err)
			}
			cred = refreshed
		}

		if cred.IsExpired() {
			return "", "", fmt.Errorf(
				"%s credentials expired. Run: khunquant auth login --provider %s",
				credKey, credKey,
			)
		}

		projectID := cred.ProjectID
		if projectID == "" {
			fetchedID, err := FetchAntigravityProjectID(cred.AccessToken)
			if err != nil {
				logger.WarnCF("provider.antigravity", "Could not fetch project ID, using fallback", map[string]any{
					"error": err.Error(),
				})
				projectID = "rising-fact-p41fc"
			} else {
				projectID = fetchedID
				cred.ProjectID = projectID
				_ = auth.SetCredential(credKey, cred)
			}
		}

		return cred.AccessToken, projectID, nil
	}
}

// FetchAntigravityProjectID retrieves the Google Cloud project ID from the loadCodeAssist endpoint.
func FetchAntigravityProjectID(accessToken string) (string, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"ideType":    "IDE_UNSPECIFIED",
			"platform":   "PLATFORM_UNSPECIFIED",
			"pluginType": "GEMINI",
		},
	})

	req, err := http.NewRequest("POST", antigravityGenerateBaseURL+"/v1internal:loadCodeAssist", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", antigravityHTTPUserAgent)
	req.Header.Set("X-Goog-Api-Client", antigravityXGoogClient)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading loadCodeAssist response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("loadCodeAssist failed: %s", string(body))
	}

	var result struct {
		CloudAICompanionProject string `json:"cloudaicompanionProject"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	if result.CloudAICompanionProject == "" {
		return "", fmt.Errorf("no project ID in loadCodeAssist response")
	}

	return result.CloudAICompanionProject, nil
}

// FetchAntigravityModels fetches available models from the Cloud Code Assist API.
func FetchAntigravityModels(accessToken, projectID string) ([]AntigravityModelInfo, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"project": projectID,
	})

	req, err := http.NewRequest("POST", antigravityGenerateBaseURL+"/v1internal:fetchAvailableModels", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", antigravityHTTPUserAgent)
	req.Header.Set("X-Goog-Api-Client", antigravityXGoogClient)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading fetchAvailableModels response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"fetchAvailableModels failed (HTTP %d): %s",
			resp.StatusCode,
			truncateString(string(body), 200),
		)
	}

	var result struct {
		Models map[string]struct {
			DisplayName string `json:"displayName"`
			QuotaInfo   struct {
				RemainingFraction any    `json:"remainingFraction"`
				ResetTime         string `json:"resetTime"`
				IsExhausted       bool   `json:"isExhausted"`
			} `json:"quotaInfo"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parsing models response: %w", err)
	}

	var models []AntigravityModelInfo
	for id, info := range result.Models {
		models = append(models, AntigravityModelInfo{
			ID:          id,
			DisplayName: info.DisplayName,
			IsExhausted: info.QuotaInfo.IsExhausted,
		})
	}

	return models, nil
}

type AntigravityModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	IsExhausted bool   `json:"is_exhausted"`
}

// --- Helpers ---

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func randomString(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[rand.Intn(len(letters))]
	}
	return string(b)
}

func (p *AntigravityProvider) parseAntigravityError(statusCode int, body []byte) error {
	var errResp struct {
		Error struct {
			Code    int              `json:"code"`
			Message string           `json:"message"`
			Status  string           `json:"status"`
			Details []map[string]any `json:"details"`
		} `json:"error"`
	}

	if err := json.Unmarshal(body, &errResp); err != nil {
		return fmt.Errorf("antigravity API error (HTTP %d): %s", statusCode, truncateString(string(body), 500))
	}

	// When to come back: the quota's reset, else the delay the server asks for.
	reset := ""
	for _, detail := range errResp.Error.Details {
		typeVal, _ := detail["@type"].(string)
		if metadata, ok := detail["metadata"].(map[string]any); ok && strings.HasSuffix(typeVal, "ErrorInfo") {
			if delay, ok := metadata["quotaResetDelay"].(string); ok {
				reset = fmt.Sprintf(" (reset in %s)", delay)
				break
			}
		}
		if delay, ok := detail["retryDelay"].(string); ok && strings.HasSuffix(typeVal, "RetryInfo") {
			reset = fmt.Sprintf(" (retry after %s)", delay)
		}
	}

	msg := errResp.Error.Message
	if statusCode == 429 {
		return fmt.Errorf("antigravity rate limit exceeded (status: 429): %s%s", msg, reset)
	}
	return fmt.Errorf("antigravity API error (status: %d %s): %s%s", statusCode, errResp.Error.Status, msg, reset)
}
