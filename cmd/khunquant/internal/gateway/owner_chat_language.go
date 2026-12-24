package gateway

import (
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
)

// chatLanguage is the language the owner writes to the bot in, as last read. There is one
// per process, whoever asks: a read parses the owner's whole conversation.
type chatLanguage struct {
	mu   sync.Mutex
	key  string // the session it was read from
	at   time.Time
	lang string
}

// ownerChatLanguage is the language of the owner's own latest messages in their direct chat
// with the bot, "" when they do not tell. It is read at most every ownerLanguageTTL, only by
// a caller that found no language set (noticeLanguage), and nothing of a message is kept: a
// read that fails, or a conversation that was just cleared, leaves the last answer.
func ownerChatLanguage(d assemblyDeps) string {
	if d.AgentLoop == nil || d.Shared == nil {
		return ""
	}
	key := ownerChatSession(d.Cfg)
	if key == "" {
		return ""
	}
	now := d.nowFn()()
	c := &d.Shared.chatLang
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key {
		c.key, c.lang, c.at = key, "", time.Time{} // another owner
	}
	if !c.at.IsZero() && !now.Before(c.at) && now.Sub(c.at) < ownerLanguageTTL {
		return c.lang
	}
	c.at = now
	texts, err := d.AgentLoop.UserTexts(key)
	if err != nil {
		logger.DebugCF("gateway", "The owner's conversation could not be read for its language", map[string]any{"error": err.Error()})
		return c.lang
	}
	if lang := intent.ChatLanguage(texts); lang != "" {
		c.lang = lang
	}
	return c.lang
}

// ownerChatSession is the key of the session that only the owner writes in, or "". A stored
// message does not say who wrote it, so the session must: with session.dm_scope "main" every
// direct chat, each scheduled job and the system's own turns share one, which tells nothing
// about the owner.
func ownerChatSession(cfg *config.Config) string {
	eff := cfg.Proactive.Effective()
	if !eff.CanDeliver() {
		return ""
	}
	key := notify.OwnerSessionKey(cfg, eff.Owner, routing.NewRouteResolver(cfg).DefaultAgentID())
	if parsed := routing.ParseAgentSessionKey(key); parsed == nil || parsed.Rest == routing.DefaultMainKey {
		return ""
	}
	return key
}
