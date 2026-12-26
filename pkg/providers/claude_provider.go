package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	anthropicprovider "github.com/cryptoquantumwave/khunquant/pkg/providers/anthropic"
	anthropicmessages "github.com/cryptoquantumwave/khunquant/pkg/providers/anthropic_messages"
)

type ClaudeProvider struct {
	delegate *anthropicprovider.Provider
	// search opens the API's web search tool. A Claude subscription has it within its
	// usage; with an API key every search is billed, so the owner switches it on.
	search bool
}

// claudeSubscriptionToken begins the token of a Claude subscription (`claude setup-token`).
const claudeSubscriptionToken = "sk-ant-oat"

// IsClaudeSubscriptionToken reports whether a stored Anthropic credential is the login of a
// subscription rather than an API key. Both are kept as the same kind of token.
func IsClaudeSubscriptionToken(token string) bool {
	return strings.HasPrefix(token, claudeSubscriptionToken)
}

func NewClaudeProvider(token string) *ClaudeProvider {
	return &ClaudeProvider{
		delegate: anthropicprovider.NewProvider(token),
	}
}

func NewClaudeProviderWithBaseURL(token, apiBase string) *ClaudeProvider {
	return &ClaudeProvider{
		delegate: anthropicprovider.NewProviderWithBaseURL(token, apiBase),
	}
}

func NewClaudeProviderWithTokenSource(token string, tokenSource func() (string, error)) *ClaudeProvider {
	return &ClaudeProvider{
		delegate: anthropicprovider.NewProviderWithTokenSource(token, tokenSource),
	}
}

func NewClaudeProviderWithTokenSourceAndBaseURL(
	token string, tokenSource func() (string, error), apiBase string,
) *ClaudeProvider {
	return &ClaudeProvider{
		delegate: anthropicprovider.NewProviderWithTokenSourceAndBaseURL(token, tokenSource, apiBase),
	}
}

func newClaudeProviderWithDelegate(delegate *anthropicprovider.Provider) *ClaudeProvider {
	return &ClaudeProvider{delegate: delegate}
}

func (p *ClaudeProvider) Chat(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string, options map[string]any,
) (*LLMResponse, error) {
	if p.search && IsSearchCall(tools, options) {
		resp, err := p.delegate.Search(ctx, messages, model, options)
		return resp, searchCallError(anthropicprovider.StatusOf(err), err)
	}
	resp, err := p.delegate.Chat(ctx, messages, tools, model, options)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// searchCallError marks the error of a search call when the backend refused the tool.
func searchCallError(status int, err error) error {
	if err != nil && searchToolRefused(status, err.Error()) {
		return fmt.Errorf("%w: %w", ErrSearchToolRefused, err)
	}
	return err
}

// HasNativeSearch reports whether a search call would search (NativeSearcher).
func (p *ClaudeProvider) HasNativeSearch() bool { return p.search }

// SearchesApart says that a search is a call of its own (SeparateSearcher). The API could
// search beside our tools, but then the history has to carry its search blocks back, which
// our messages do not hold, and no gate would see the search.
func (p *ClaudeProvider) SearchesApart() bool { return true }

// anthropicMessagesSearcher is the plain Messages API provider with the API's web search
// switched on (config: web_search). It is built only then, because its searches are billed.
type anthropicMessagesSearcher struct{ *anthropicmessages.Provider }

func (p anthropicMessagesSearcher) HasNativeSearch() bool { return true }
func (p anthropicMessagesSearcher) SearchesApart() bool   { return true }

func (p anthropicMessagesSearcher) Chat(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string, options map[string]any,
) (*LLMResponse, error) {
	if !IsSearchCall(tools, options) {
		return p.Provider.Chat(ctx, messages, tools, model, options)
	}
	resp, err := p.Search(ctx, messages, model, options)
	status := 0
	if errors.Is(err, anthropicmessages.ErrBadRequest) {
		status = http.StatusBadRequest
	}
	return resp, searchCallError(status, err)
}

func (p *ClaudeProvider) GetDefaultModel() string {
	return p.delegate.GetDefaultModel()
}

func createClaudeTokenSource() func() (string, error) {
	return func() (string, error) {
		cred, err := getCredential("anthropic")
		if err != nil {
			return "", fmt.Errorf("loading auth credentials: %w", err)
		}
		if cred == nil {
			return "", fmt.Errorf("no credentials for anthropic. Run: khunquant auth login --provider anthropic")
		}
		return cred.AccessToken, nil
	}
}
