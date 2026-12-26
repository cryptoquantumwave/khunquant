package anthropicprovider

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/common"
)

// Search makes a call in which the model may do nothing but search the web, with the API's
// own search tool. It reports the searches and the pages of the API's citation data.
//
// The tool is the first version (web_search_20250305): every model takes it, and it runs no
// code of the model's to filter the results, as the later ones do.
func (p *Provider) Search(ctx context.Context, messages []Message, model string, options map[string]any) (*LLMResponse, error) {
	return p.chat(ctx, runSearch, messages, nil, model, options)
}

func runSearch(params anthropic.MessageNewParams, send sendFunc) (*LLMResponse, error) {
	params.Temperature = anthropic.MessageNewParams{}.Temperature // newer models refuse any
	params.MaxTokens = max(params.MaxTokens, common.ClaudeSearchMinTokens)
	params.Tools = []anthropic.ToolUnionParam{{OfWebSearchTool20250305: &anthropic.WebSearchTool20250305Param{
		MaxUses: anthropic.Int(common.ClaudeSearchMaxUses),
	}}}

	var found common.WebFindings
	out := &LLMResponse{Usage: &UsageInfo{}}
	for pauses := 0; ; pauses++ {
		msg, err := send(params)
		if err != nil {
			return nil, err
		}
		addFindings(&found, msg)
		part := parseResponse(msg)
		out.Content += part.Content
		out.Reasoning += part.Reasoning
		out.FinishReason = part.FinishReason
		out.Usage.PromptTokens += part.Usage.PromptTokens
		out.Usage.CompletionTokens += part.Usage.CompletionTokens
		out.Usage.TotalTokens += part.Usage.TotalTokens
		if msg.StopReason != anthropic.StopReasonPauseTurn {
			break
		}
		if pauses == common.ClaudeSearchMaxPauses {
			out.FinishReason = "length"
			break
		}
		// The paused answer goes back as it came, with the same tools.
		params.Messages = append(params.Messages, msg.ToParam())
	}
	if err := found.Failed(); err != nil {
		return nil, err
	}
	out.NativeSearches, out.Citations = found.Searches, found.Citations()
	return out, nil
}

// addFindings reads the content blocks of a search call.
func addFindings(f *common.WebFindings, msg *anthropic.Message) {
	for _, b := range msg.Content {
		switch b.Type {
		case "server_tool_use":
			var in struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(b.Input, &in)
			f.AddSearch(in.Query)
		case "web_search_tool_result":
			c := b.AsWebSearchToolResult().Content
			if c.ErrorCode != "" {
				f.ErrorCode = string(c.ErrorCode)
				continue
			}
			f.Answered++
			for _, r := range c.OfWebSearchResultBlockArray {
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
}

// StatusOf is the HTTP status of an API error, 0 for any other error.
func StatusOf(err error) int {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}
