package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
)

// AppendAssistantMessage adds content to sessionKey's history as an assistant
// message and saves it. It is how a message the assistant sent on its own
// initiative (a proactive notification) becomes part of the conversation, so
// that a reply such as "yes, do it" has something to refer to.
//
// It takes the session's lock, waiting for a running turn to finish, so the
// message can never land between a tool call and its result; it honours ctx
// while waiting. It does no summarisation or compression of its own: the next
// turn on the session does that as usual.
//
// The session belongs to the agent named in the key ("agent:<id>:..."), which
// is the agent an inbound message for that key would be handled by; a key that
// names no registered agent falls back to the default agent. A session that
// does not exist yet is created, exactly as the first inbound message would.
func (al *AgentLoop) AppendAssistantMessage(ctx context.Context, sessionKey, content string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return errors.New("append assistant message: empty session key")
	}
	if strings.TrimSpace(content) == "" {
		return errors.New("append assistant message: empty content")
	}

	agent := al.agentOfSession(sessionKey)
	if agent == nil {
		return errors.New("append assistant message: no session store")
	}

	return al.WithSessionLockContext(ctx, sessionKey, func(context.Context) error {
		agent.Sessions.AddMessage(sessionKey, "assistant", content)
		if err := agent.Sessions.Save(sessionKey); err != nil {
			return fmt.Errorf("append assistant message: save session: %w", err)
		}
		return nil
	})
}

// agentOfSession is the agent whose store holds sessionKey: the one the key names, else the
// default agent. nil when there is none with a store.
func (al *AgentLoop) agentOfSession(sessionKey string) *AgentInstance {
	registry := al.GetRegistry()
	if registry == nil {
		return nil
	}
	agent := registry.GetDefaultAgent()
	if parsed := routing.ParseAgentSessionKey(sessionKey); parsed != nil {
		if a, ok := registry.GetAgent(parsed.AgentID); ok {
			agent = a
		}
	}
	if agent == nil || agent.Sessions == nil {
		return nil
	}
	return agent
}

// UserTexts returns the texts of the messages a person wrote in sessionKey, oldest first. It
// is an error when the session cannot be read; one that does not exist has none. It does not
// wait for a turn that is running on the session.
func (al *AgentLoop) UserTexts(sessionKey string) ([]string, error) {
	agent := al.agentOfSession(sessionKey)
	if agent == nil {
		return nil, errors.New("user texts: no session store")
	}
	var history []providers.Message
	if r, ok := agent.Sessions.(interface {
		ReadHistory(key string) ([]providers.Message, error)
	}); ok {
		var err error
		if history, err = r.ReadHistory(sessionKey); err != nil {
			return nil, fmt.Errorf("user texts: %w", err)
		}
	} else {
		history = agent.Sessions.GetHistory(sessionKey)
	}
	var out []string
	for _, m := range history {
		if m.Role == "user" && m.ToolCallID == "" && !notAPersonsWords(m) {
			out = append(out, m.Content)
		}
	}
	return out, nil
}
