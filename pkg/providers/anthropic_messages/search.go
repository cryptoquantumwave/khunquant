package anthropicmessages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/common"
)

// Search makes a call in which the model may do nothing but search the web, with the API's
// own search tool. It is the counterpart of Provider.Search in the SDK-based adapter.
func (p *Provider) Search(ctx context.Context, messages []Message, model string, options map[string]any) (*LLMResponse, error) {
	if p.apiKey == "" {
		return nil, errors.New("API key not configured")
	}
	req, err := buildRequestBody(messages, nil, model, options)
	if err != nil {
		return nil, fmt.Errorf("building request body: %w", err)
	}
	delete(req, "temperature") // newer models refuse any
	req["max_tokens"] = max(req["max_tokens"].(int64), common.ClaudeSearchMinTokens)
	req["tools"] = []any{map[string]any{"type": "web_search_20250305", "name": "web_search", "max_uses": common.ClaudeSearchMaxUses}}

	var found common.WebFindings
	out := &LLMResponse{Usage: &UsageInfo{}}
	for pauses := 0; ; pauses++ {
		body, err := p.send(ctx, req)
		if err != nil {
			return nil, err
		}
		part, err := parseResponseBody(body)
		if err != nil {
			return nil, err
		}
		var raw struct {
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, fmt.Errorf("parsing JSON response: %w", err)
		}
		if err := addFindings(&found, raw.Content); err != nil {
			return nil, err
		}
		out.Content += part.Content
		out.FinishReason = part.FinishReason
		out.Usage.PromptTokens += part.Usage.PromptTokens
		out.Usage.CompletionTokens += part.Usage.CompletionTokens
		out.Usage.TotalTokens += part.Usage.TotalTokens
		if raw.StopReason != "pause_turn" {
			break
		}
		if pauses == common.ClaudeSearchMaxPauses {
			out.FinishReason = "length"
			break
		}
		// The paused answer goes back byte for byte, with the same tools.
		msgs, _ := req["messages"].([]any)
		req["messages"] = append(msgs, map[string]any{"role": "assistant", "content": raw.Content})
	}
	if err := found.Failed(); err != nil {
		return nil, err
	}
	out.NativeSearches, out.Citations = found.Searches, found.Citations()
	return out, nil
}

// addFindings reads the content blocks of a search call.
func addFindings(f *common.WebFindings, content json.RawMessage) error {
	var blocks []struct {
		Type  string `json:"type"`
		Input struct {
			Query string `json:"query"`
		} `json:"input"`
		Content   json.RawMessage `json:"content"` // a list of results, or one error
		Citations []struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"citations"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return fmt.Errorf("parsing the search answer: %w", err)
	}
	for _, b := range blocks {
		switch b.Type {
		case "server_tool_use":
			f.AddSearch(b.Input.Query)
		case "web_search_tool_result":
			if strings.HasPrefix(strings.TrimSpace(string(b.Content)), "{") {
				var e struct {
					ErrorCode string `json:"error_code"`
				}
				_ = json.Unmarshal(b.Content, &e)
				f.ErrorCode = "failed"
				if e.ErrorCode != "" {
					f.ErrorCode = e.ErrorCode
				}
				continue
			}
			var results []struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(b.Content, &results); err != nil {
				return fmt.Errorf("parsing the search results: %w", err)
			}
			f.Answered++
			for _, r := range results {
				f.Sources = append(f.Sources, r.URL)
			}
		case "text":
			for _, c := range b.Citations {
				if c.Type == "web_search_result_location" {
					f.Cited = append(f.Cited, c.URL)
				}
			}
		}
	}
	return nil
}
