package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// defaultIdentityWait is how long a message that needs the bot's username waits
// for it when it is not known yet.
const defaultIdentityWait = 3 * time.Second

var defaultIdentityBackoff = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	time.Minute,
	5 * time.Minute,
}

// botIdentity is what getMe says about the bot. telego's Bot.Username and Bot.ID
// are never used: they call getMe once, with no deadline, and keep the failure.
type botIdentity struct {
	id       int64
	username string
}

func (c *TelegramChannel) fetchIdentity(ctx context.Context) error {
	me, err := c.bot.GetMe(ctx)
	if err != nil {
		return err
	}
	if c.me.CompareAndSwap(nil, &botIdentity{id: me.ID, username: me.Username}) {
		logger.InfoCF("telegram", "Telegram bot connected", map[string]any{
			"username": me.Username,
		})
	}
	return nil
}

// resolveIdentity asks getMe until it answers or the channel stops.
func (c *TelegramChannel) resolveIdentity(ctx context.Context, backoff []time.Duration) {
	for attempt := 0; c.me.Load() == nil; attempt++ {
		err := c.fetchIdentity(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		delay := backoff[min(attempt, len(backoff)-1)]
		logger.WarnCF("telegram", "Telegram is not reachable yet, retrying", map[string]any{
			"error": err.Error(), "retry_in": delay.String(),
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// lookupIdentity returns the bot's identity, asking for it once within a short
// limit if it is not known yet. It returns nil when it stays unknown.
func (c *TelegramChannel) lookupIdentity() *botIdentity {
	if me := c.me.Load(); me != nil || c.bot == nil {
		return me
	}
	parent := c.ctx
	if parent == nil {
		parent = context.Background()
	}
	wait := c.identityWait
	if wait == 0 {
		wait = defaultIdentityWait
	}
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	if err := c.fetchIdentity(ctx); err != nil {
		logger.WarnCF("telegram", "Bot username is not known yet", map[string]any{
			"error": err.Error(),
		})
	}
	return c.me.Load()
}

// tokenBotID is the number a bot token starts with, which is the bot's user ID.
func tokenBotID(token string) int64 {
	prefix, _, ok := strings.Cut(token, ":")
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(prefix, 10, 64)
	if err != nil {
		return 0
	}
	return id
}
