package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/channels"
	"github.com/cryptoquantumwave/khunquant/pkg/commands"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/identity"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/media"
	"github.com/cryptoquantumwave/khunquant/pkg/pairing"
	"github.com/cryptoquantumwave/khunquant/pkg/utils"
)

var (
	reHeading    = regexp.MustCompile(`^#{1,6}\s+(.+)$`)
	reQuoteLine  = regexp.MustCompile(`^[ \t]{0,3}>[ \t]?(.*)$`)
	reLink       = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	reBoldStar   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reBoldUnder  = regexp.MustCompile(`__(.+?)__`)
	reItalic     = regexp.MustCompile(`_([^_]+)_`)
	reStrike     = regexp.MustCompile(`~~(.+?)~~`)
	reListItem   = regexp.MustCompile(`^[-*]\s+`)
	reCodeBlock  = regexp.MustCompile("```[\\w]*\\n?([\\s\\S]*?)```")
	reInlineCode = regexp.MustCompile("`([^`]+)`")
	reRawURL     = regexp.MustCompile(`https?://[^\s<]+`)
)

// maxMessageLength is the length the Manager splits messages to; the Bot API's
// own limit (4096) is checked after HTML conversion in SendWithIDs.
const maxMessageLength = 4000

const (
	// longPollSeconds is how long Telegram holds a getUpdates with nothing to give.
	longPollSeconds = 30

	pollRetryDelay    = 8 * time.Second
	pollRetryMaxDelay = 2 * time.Minute

	// defaultStopGrace is how long Stop lets running handlers finish before it
	// cancels what they are waiting for.
	defaultStopGrace = 3 * time.Second
)

type TelegramChannel struct {
	*channels.BaseChannel
	bot     *telego.Bot
	bh      *th.BotHandler
	config  *config.Config
	ctx     context.Context
	cancel  context.CancelFunc

	registerFunc     func(context.Context, []commands.Definition) error
	commandRegCancel context.CancelFunc

	// me is nil until getMe has answered (see identity.go).
	me atomic.Pointer[botIdentity]

	// The time limits, set by NewTelegramChannel; tests shorten them.
	caller          *boundedCaller
	longPollSeconds int
	pollDelay       time.Duration
	pollMaxDelay    time.Duration
	identityBackoff []time.Duration
	identityWait    time.Duration
	stopGrace       time.Duration
}

func NewTelegramChannel(cfg *config.Config, bus *bus.MessageBus) (*TelegramChannel, error) {
	var opts []telego.BotOption
	telegramCfg := cfg.Channels.Telegram

	var proxy func(*http.Request) (*url.URL, error)
	if telegramCfg.Proxy != "" {
		proxyURL, parseErr := url.Parse(telegramCfg.Proxy)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid proxy URL %q: %w", telegramCfg.Proxy, parseErr)
		}
		proxy = http.ProxyURL(proxyURL)
	} else if os.Getenv("HTTP_PROXY") != "" || os.Getenv("HTTPS_PROXY") != "" {
		// Use environment proxy if configured
		proxy = http.ProxyFromEnvironment
	}
	caller := newBoundedCaller(telegramCfg.Token.String(), proxy)
	opts = append(opts, telego.WithAPICaller(caller))

	if baseURL := strings.TrimRight(strings.TrimSpace(telegramCfg.BaseURL), "/"); baseURL != "" {
		opts = append(opts, telego.WithAPIServer(baseURL))
	}
	opts = append(opts, telego.WithLogger(logger.NewLogger("telego")))

	bot, err := telego.NewBot(telegramCfg.Token.String(), opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create telegram bot: %w", err)
	}

	base := channels.NewBaseChannel(
		"telegram",
		telegramCfg,
		bus,
		telegramCfg.AllowFrom,
		channels.WithMaxMessageLength(maxMessageLength),
		channels.WithGroupTrigger(telegramCfg.GroupTrigger),
		channels.WithReasoningChannelID(telegramCfg.ReasoningChannelID),
	)

	return &TelegramChannel{
		BaseChannel:     base,
		bot:             bot,
		config:          cfg,
		caller:          caller,
		longPollSeconds: longPollSeconds,
		pollDelay:       pollRetryDelay,
		pollMaxDelay:    pollRetryMaxDelay,
		identityBackoff: defaultIdentityBackoff,
		identityWait:    defaultIdentityWait,
		stopGrace:       defaultStopGrace,
	}, nil
}

func (c *TelegramChannel) Start(ctx context.Context) error {
	logger.InfoC("telegram", "Starting Telegram bot (polling mode)...")

	c.ctx, c.cancel = context.WithCancel(ctx)

	// proxyUpdates is a persistent channel fed by runPollingWithBackoff.
	// BotHandler stays connected to it across reconnections.
	proxyUpdates := make(chan telego.Update, 100)

	bh, err := th.NewBotHandler(c.bot, proxyUpdates)
	if err != nil {
		c.cancel()
		return fmt.Errorf("failed to create bot handler: %w", err)
	}
	c.bh = bh

	bh.HandleMessage(func(ctx *th.Context, message telego.Message) error {
		return c.handleMessage(ctx, &message)
	}, th.AnyMessage())

	// A tap on an inline button is a control input, never a message: it goes to
	// the control router and no further (see callback.go).
	bh.HandleCallbackQuery(func(ctx *th.Context, query telego.CallbackQuery) error {
		return c.handleCallbackQuery(ctx, &query)
	}, th.AnyCallbackQuery())

	// With learning on, a thumbs reaction is the owner's verdict on a message (see
	// reaction.go). Without it the bot does not ask for these updates at all.
	if c.learningOn() {
		bh.HandleMessageReaction(func(ctx *th.Context, r telego.MessageReactionUpdated) error {
			return c.handleReaction(ctx, &r)
		}, th.AnyMessageReaction())
	}

	c.SetRunning(true)

	// Start must not wait for Telegram: the manager starts the other channels
	// after this one.
	go c.resolveIdentity(c.ctx, c.identityBackoff)

	c.startCommandRegistration(c.ctx, commands.BuiltinDefinitions())

	go c.runPollingWithBackoff(c.ctx, proxyUpdates)

	go func() {
		if err := bh.Start(); err != nil {
			logger.ErrorCF("telegram", "Bot handler failed", map[string]any{
				"error": err.Error(),
			})
		}
	}()

	return nil
}

// allowedUpdates is the list of update types the bot asks Telegram for. It is
// explicit because Telegram otherwise keeps the previous setting, and a bot that
// has never set one receives every type: the handlers registered in Start cover
// exactly these two (a message, and a tap on an inline button), so asking for
// more would only deliver updates that are dropped; with proactive learning on, a
// reaction to a message is the third (reaction.go). A fresh slice each call, as
// telego keeps the one it is given.
func allowedUpdates(learning bool) []string {
	u := []string{telego.MessageUpdates, telego.CallbackQueryUpdates}
	if learning {
		u = append(u, telego.MessageReactionUpdates)
	}
	return u
}

// SupportsActions implements channels.ActionRenderer: bus.Action buttons are
// shown as an inline keyboard. The text fallback of the actions stays in the
// message body (see SendWithIDs).
func (c *TelegramChannel) SupportsActions() bool { return true }

// runPollingWithBackoff starts long polling and forwards updates to proxyUpdates.
// On failure it retries with exponential backoff starting at 8s, capped at 2 minutes.
// The delay starts over when a getUpdates succeeded since the last drop, unless
// Telegram now refuses the poll in a way that waiting does not fix.
func (c *TelegramChannel) runPollingWithBackoff(ctx context.Context, proxyUpdates chan<- telego.Update) {
	defer close(proxyUpdates)

	delay := c.pollDelay
	// Telegram sends a batch again until a later getUpdates asks past it, so a
	// restarted poll carries on from what was already forwarded.
	offset := 0

	for {
		if ctx.Err() != nil {
			return
		}

		// retryTimeout=0 disables telego's built-in fixed retry so the channel
		// closes immediately on error, giving us full control over backoff.
		updates, err := c.bot.UpdatesViaLongPolling(ctx, &telego.GetUpdatesParams{
			Offset:         offset,
			Timeout:        c.longPollSeconds,
			AllowedUpdates: allowedUpdates(c.learningOn()),
		}, telego.WithLongPollingRetryTimeout(0))

		message, fields := "Long polling connection dropped, retrying", map[string]any{}
		if err != nil {
			message = "Failed to start long polling, retrying"
			fields["error"] = err.Error()
		} else {
			for update := range updates {
				select {
				case <-ctx.Done():
					return
				case proxyUpdates <- update:
					offset = update.UpdateID + 1
				}
			}
		}
		if ctx.Err() != nil {
			return
		}

		succeeded, refusal := c.caller.takePollResult()
		if succeeded && !refusedForGood(refusal) {
			delay = c.pollDelay
		}
		wait := delay
		if refusal != nil {
			fields["reason"] = strings.ReplaceAll(refusal.Error(), c.bot.Token(), "<token>")
			if refusal.ErrorCode == http.StatusTooManyRequests && refusal.Parameters != nil {
				wait = max(wait, time.Duration(refusal.Parameters.RetryAfter)*time.Second)
			}
		}
		fields["retry_in"] = wait.String()
		logger.ErrorCF("telegram", message, fields)

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		delay = min(delay*2, c.pollMaxDelay)
	}
}

// refusedForGood reports a refusal that retrying sooner cannot help: a token
// that is not accepted, or another process polling with it.
func refusedForGood(refusal *ta.Error) bool {
	if refusal == nil {
		return false
	}
	switch refusal.ErrorCode {
	case http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict:
		return true
	}
	return false
}

func (c *TelegramChannel) Stop(ctx context.Context) error {
	logger.InfoC("telegram", "Stopping Telegram bot...")
	c.SetRunning(false)

	// Stop the bot handler. This cancels the handlers' own context; the wait is
	// short so that one stuck on c.ctx is released by the cancel below.
	if c.bh != nil {
		waitCtx, waitCancel := context.WithTimeout(ctx, c.stopGrace)
		_ = c.bh.StopWithContext(waitCtx)
		waitCancel()
	}

	// Cancel our context (stops long polling)
	if c.cancel != nil {
		c.cancel()
	}
	if c.commandRegCancel != nil {
		c.commandRegCancel()
	}

	return nil
}

// Send implements channels.Channel. It delegates to SendWithIDs so there is a
// single send path.
func (c *TelegramChannel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	_, err := c.SendWithIDs(ctx, msg)
	return err
}

// SendWithIDs implements channels.IDReportingSender. It returns the Bot API
// message ID (as a decimal string) of every message it created, in send order:
// one per chunk, more than one when HTML expansion forces a re-split. If a
// later chunk fails, the IDs of the earlier ones are still returned.
func (c *TelegramChannel) SendWithIDs(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}

	chatID, threadID, err := parseTelegramChatID(msg.ChatID)
	if err != nil {
		return nil, fmt.Errorf("invalid chat ID %s: %w", msg.ChatID, channels.ErrSendFailed)
	}

	if msg.Content == "" {
		return nil, nil
	}

	// The Manager already splits messages to ≤4000 chars (WithMaxMessageLength),
	// so msg.Content is guaranteed to be within that limit. We still need to
	// check if HTML expansion pushes it beyond Telegram's 4096-char API limit.
	replyToID := msg.ReplyToMessageID
	silent := msg.DisableNotification
	var ids []string

	// Buttons: the text fallback of the actions stays in the body (the Manager
	// leaves it out for a channel that renders actions, and a client that cannot
	// show an inline keyboard still has the commands), and the keyboard goes on the
	// last message only. If any action cannot be encoded the message goes without a
	// keyboard: all of them or none.
	queue := []string{msg.Content}
	var markup *telego.InlineKeyboardMarkup
	if len(msg.Actions) > 0 {
		queue = channels.AppendActionFooter(queue, msg.Actions, maxMessageLength)
		var kbErr error
		if markup, kbErr = buildKeyboard(msg.Actions); kbErr != nil {
			logger.WarnCF("telegram", "Invalid message actions, sending the message without buttons", map[string]any{
				"intervention_id": msg.InterventionID,
				"actions":         len(msg.Actions),
				"error":           kbErr.Error(),
			})
			markup = nil
		}
	}

	for len(queue) > 0 {
		chunk := queue[0]
		queue = queue[1:]
		// Only the message that ends up last carries the keyboard, including when
		// HTML expansion splits a chunk further (those parts are pushed back on
		// the queue and come through here again).
		var kb *telego.InlineKeyboardMarkup
		if len(queue) == 0 {
			kb = markup
		}

		htmlContent := markdownToTelegramHTML(chunk)

		if len([]rune(htmlContent)) > 4096 {
			runeChunk := []rune(chunk)
			ratio := float64(len(runeChunk)) / float64(len([]rune(htmlContent)))
			smallerLen := int(float64(4096) * ratio * 0.95) // 5% safety margin

			// Guarantee progress: if estimated length is >= chunk length, force it smaller
			if smallerLen >= len(runeChunk) {
				smallerLen = len(runeChunk) - 1
			}

			if smallerLen <= 0 {
				id, err := c.sendHTMLChunk(ctx, chatID, threadID, htmlContent, chunk, replyToID, silent, kb)
				if err != nil {
					return ids, err
				}
				if id != "" {
					ids = append(ids, id)
				}
				replyToID = ""
				continue
			}

			// Use the estimated smaller length as a guide for SplitMessage.
			// SplitMessage will find natural break points (newlines/spaces) and respect code blocks.
			subChunks := channels.SplitMessage(chunk, smallerLen)

			// Safety fallback: If SplitMessage failed to shorten the chunk, force a manual hard split.
			if len(subChunks) == 1 && subChunks[0] == chunk {
				part1 := string(runeChunk[:smallerLen])
				part2 := string(runeChunk[smallerLen:])
				subChunks = []string{part1, part2}
			}

			// Filter out empty chunks to avoid sending empty messages to Telegram.
			nonEmpty := make([]string, 0, len(subChunks))
			for _, s := range subChunks {
				if s != "" {
					nonEmpty = append(nonEmpty, s)
				}
			}

			// Push sub-chunks back to the front of the queue
			queue = append(nonEmpty, queue...)
			continue
		}

		id, err := c.sendHTMLChunk(ctx, chatID, threadID, htmlContent, chunk, replyToID, silent, kb)
		if err != nil {
			return ids, err
		}
		if id != "" {
			ids = append(ids, id)
		}
		// Only the first chunk should be a reply; subsequent chunks are normal messages.
		replyToID = ""
	}

	return ids, nil
}

// sendHTMLChunk sends a single HTML message, falling back to the original
// markdown as plain text on parse failure so users never see raw HTML tags.
// It returns the ID of the message that was actually created (the plain-text
// fallback when the HTML attempt was rejected), as a decimal string.
func (c *TelegramChannel) sendHTMLChunk(
	ctx context.Context, chatID int64, threadID int, htmlContent, mdFallback string, replyToID string, silent bool,
	markup *telego.InlineKeyboardMarkup,
) (string, error) {
	tgMsg := tu.Message(tu.ID(chatID), htmlContent)
	tgMsg.ParseMode = telego.ModeHTML
	tgMsg.MessageThreadID = threadID
	tgMsg.DisableNotification = silent
	if markup != nil {
		tgMsg.ReplyMarkup = markup
	}

	if replyToID != "" {
		if mid, parseErr := strconv.Atoi(replyToID); parseErr == nil {
			tgMsg.ReplyParameters = &telego.ReplyParameters{
				MessageID: mid,
			}
		}
	}

	sent, err := c.bot.SendMessage(ctx, tgMsg)
	if err != nil && callInterrupted(err) {
		// Telegram may have taken the message, so another form of it now could
		// post it twice. The manager decides about a retry.
		logger.ErrorCF("telegram", "Send got no answer", map[string]any{"error": err.Error()})
		return "", fmt.Errorf("telegram send: %w", channels.ErrTemporary)
	}
	if err != nil {
		logger.ErrorCF("telegram", "HTML parse failed, falling back to plain text", map[string]any{
			"error": err.Error(),
		})
		tgMsg.Text = mdFallback
		tgMsg.ParseMode = ""
		if sent, err = c.bot.SendMessage(ctx, tgMsg); err != nil && markup != nil && !callInterrupted(err) {
			// If the keyboard is what the API refused, the message still goes out:
			// its text carries the commands.
			logger.ErrorCF("telegram", "Send with buttons failed, retrying without them", map[string]any{
				"error": err.Error(),
			})
			tgMsg.ReplyMarkup = nil
			sent, err = c.bot.SendMessage(ctx, tgMsg)
		}
		if err != nil {
			return "", fmt.Errorf("telegram send: %w", channels.ErrTemporary)
		}
	}
	if sent == nil {
		return "", nil
	}
	return strconv.Itoa(sent.MessageID), nil
}

// callInterrupted reports whether a call ran out of time or was canceled, which
// leaves unknown whether Telegram acted on it.
func callInterrupted(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		(errors.As(err, &timeout) && timeout.Timeout())
}

// maxTypingDuration limits how long the typing indicator can run.
// Prevents endless typing when the LLM fails/hangs and preSend never invokes cancel.
// Matches channels.Manager's typingStopTTL (5 min) so behavior is consistent.
const maxTypingDuration = 5 * time.Minute

// StartTyping implements channels.TypingCapable.
// It sends ChatAction(typing) immediately and then repeats every 4 seconds
// (Telegram's typing indicator expires after ~5s) in a background goroutine.
// The returned stop function is idempotent and cancels the goroutine.
// The goroutine also exits automatically after maxTypingDuration if cancel is
// never called (e.g. when the LLM fails or times out without publishing).
func (c *TelegramChannel) StartTyping(ctx context.Context, chatID string) (func(), error) {
	cid, threadID, err := parseTelegramChatID(chatID)
	if err != nil {
		return func() {}, err
	}

	action := tu.ChatAction(tu.ID(cid), telego.ChatActionTyping)
	action.MessageThreadID = threadID

	// Send the first typing action immediately
	_ = c.bot.SendChatAction(ctx, action)

	typingCtx, cancel := context.WithCancel(ctx)
	// Cap lifetime so the goroutine cannot run indefinitely if cancel is never called
	maxCtx, maxCancel := context.WithTimeout(typingCtx, maxTypingDuration)
	go func() {
		defer maxCancel()
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-maxCtx.Done():
				return
			case <-ticker.C:
				a := tu.ChatAction(tu.ID(cid), telego.ChatActionTyping)
				a.MessageThreadID = threadID
				_ = c.bot.SendChatAction(typingCtx, a)
			}
		}
	}()

	return cancel, nil
}

// EditMessage implements channels.MessageEditor.
func (c *TelegramChannel) EditMessage(ctx context.Context, chatID string, messageID string, content string) error {
	cid, _, err := parseTelegramChatID(chatID)
	if err != nil {
		return err
	}
	mid, err := strconv.Atoi(messageID)
	if err != nil {
		return err
	}
	htmlContent := markdownToTelegramHTML(content)
	editMsg := tu.EditMessageText(tu.ID(cid), mid, htmlContent)
	editMsg.ParseMode = telego.ModeHTML
	_, err = c.bot.EditMessageText(ctx, editMsg)
	return err
}

// SendPlaceholder implements channels.PlaceholderCapable.
// It sends a placeholder message (e.g. "Thinking... 💭") that will later be
// edited to the actual response via EditMessage (channels.MessageEditor).
func (c *TelegramChannel) SendPlaceholder(ctx context.Context, chatID string) (string, error) {
	phCfg := c.config.Channels.Telegram.Placeholder
	if !phCfg.Enabled {
		return "", nil
	}

	text := phCfg.Text
	if text == "" {
		text = "Thinking... 💭"
	}

	cid, threadID, err := parseTelegramChatID(chatID)
	if err != nil {
		return "", err
	}

	phMsg := tu.Message(tu.ID(cid), text)
	phMsg.MessageThreadID = threadID
	pMsg, err := c.bot.SendMessage(ctx, phMsg)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%d", pMsg.MessageID), nil
}

// SendMedia implements the channels.MediaSender interface.
func (c *TelegramChannel) SendMedia(ctx context.Context, msg bus.OutboundMediaMessage) error {
	if !c.IsRunning() {
		return channels.ErrNotRunning
	}

	chatID, threadID, err := parseTelegramChatID(msg.ChatID)
	if err != nil {
		return fmt.Errorf("invalid chat ID %s: %w", msg.ChatID, channels.ErrSendFailed)
	}

	store := c.GetMediaStore()
	if store == nil {
		return fmt.Errorf("no media store available: %w", channels.ErrSendFailed)
	}

	for _, part := range msg.Parts {
		localPath, err := store.Resolve(part.Ref)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to resolve media ref", map[string]any{
				"ref":   part.Ref,
				"error": err.Error(),
			})
			continue
		}

		file, err := os.Open(localPath)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to open media file", map[string]any{
				"path":  localPath,
				"error": err.Error(),
			})
			continue
		}

		switch part.Type {
		case "image":
			if shouldSendTelegramImageAsDocument(part, localPath) {
				docParams := &telego.SendDocumentParams{
					ChatID:          tu.ID(chatID),
					MessageThreadID: threadID,
					Document:        telego.InputFile{File: file},
					Caption:         part.Caption,
				}
				_, err = c.bot.SendDocument(ctx, docParams)
				break
			}

			params := &telego.SendPhotoParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Photo:           telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			_, err = c.bot.SendPhoto(ctx, params)
			if err != nil && shouldFallbackTelegramPhotoToDocument(err) {
				if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
					file.Close()
					return fmt.Errorf("telegram rewind media after photo failure: %w", channels.ErrTemporary)
				}

				docParams := &telego.SendDocumentParams{
					ChatID:          tu.ID(chatID),
					MessageThreadID: threadID,
					Document:        telego.InputFile{File: file},
					Caption:         part.Caption,
				}
				_, err = c.bot.SendDocument(ctx, docParams)
			}
		case "audio":
			params := &telego.SendAudioParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Audio:           telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			_, err = c.bot.SendAudio(ctx, params)
		case "video":
			params := &telego.SendVideoParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Video:           telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			_, err = c.bot.SendVideo(ctx, params)
		default: // "file" or unknown types
			params := &telego.SendDocumentParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Document:        telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			_, err = c.bot.SendDocument(ctx, params)
		}

		file.Close()

		if err != nil {
			logger.ErrorCF("telegram", "Failed to send media", map[string]any{
				"type":  part.Type,
				"error": err.Error(),
			})
			return fmt.Errorf("telegram send media: %w", channels.ErrTemporary)
		}
	}

	return nil
}

func shouldSendTelegramImageAsDocument(part bus.MediaPart, localPath string) bool {
	contentType := strings.ToLower(strings.TrimSpace(part.ContentType))
	filename := strings.ToLower(strings.TrimSpace(part.Filename))
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(localPath))
	}

	return contentType == "image/svg+xml" || ext == ".svg"
}

func shouldFallbackTelegramPhotoToDocument(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "PHOTO_INVALID_DIMENSIONS") ||
		strings.Contains(msg, "IMAGE_PROCESS_FAILED")
}

func (c *TelegramChannel) handleMessage(ctx context.Context, message *telego.Message) error {
	if message == nil {
		return fmt.Errorf("message is nil")
	}

	user := message.From
	if user == nil {
		return fmt.Errorf("message sender (user) is nil")
	}

	sender := telegramSender(user)
	platformID := sender.PlatformID

	// /pair command is handled before any allowlist check so both unknown and
	// approved users can run it in private chats.
	if message.Chat.Type == "private" && isPairCommand(message.Text) {
		c.handlePairCommand(ctx, message, sender)
		return nil
	}

	// check allowlist to avoid downloading attachments for rejected users.
	// When pairing is enabled for private chats, use a strict check where an empty
	// allow_from list means "no one approved yet" (deny-all), not "allow everyone".
	// (checkAllowList is shared with the callback path, see callback.go.)
	allowed, isPairingDM := c.checkAllowList(message.Chat.Type, sender)

	if !allowed {
		if isPairingDM {
			c.handlePairingRequest(ctx, message, sender)
		} else {
			logger.DebugCF("telegram", "Message rejected by allowlist", map[string]any{
				"user_id": platformID,
			})
		}
		return nil
	}

	chatID := message.Chat.ID

	content := ""
	mediaPaths := []string{}

	chatIDStr := fmt.Sprintf("%d", chatID)
	messageIDStr := fmt.Sprintf("%d", message.MessageID)
	scope := channels.BuildMediaScope("telegram", chatIDStr, messageIDStr)

	// Helper to register a local file with the media store
	storeMedia := func(localPath, filename string) string {
		if store := c.GetMediaStore(); store != nil {
			ref, err := store.Store(localPath, media.MediaMeta{
				Filename: filename,
				Source:   "telegram",
			}, scope)
			if err == nil {
				return ref
			}
		}
		return localPath // fallback: use raw path
	}

	if message.Text != "" {
		content += message.Text
	}

	if message.Caption != "" {
		if content != "" {
			content += "\n"
		}
		content += message.Caption
	}

	if message.Location != nil {
		if content != "" {
			content += "\n"
		}
		content += fmt.Sprintf(
			"[User location: lat=%.6f, lng=%.6f]",
			message.Location.Latitude,
			message.Location.Longitude,
		)
	}

	if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		photoPath := c.downloadPhoto(ctx, photo.FileID)
		if photoPath != "" {
			mediaPaths = append(mediaPaths, storeMedia(photoPath, "photo.jpg"))
			if content != "" {
				content += "\n"
			}
			content += "[image: photo]"
		}
	}

	if message.Voice != nil {
		voicePath := c.downloadFile(ctx, message.Voice.FileID, ".ogg")
		if voicePath != "" {
			mediaPaths = append(
				mediaPaths,
				storeMedia(voicePath, "voice.ogg"),
			)

			if content != "" {
				content += "\n"
			}
			content += "[voice]"
		}
	}

	if message.Audio != nil {
		audioPath := c.downloadFile(ctx, message.Audio.FileID, ".mp3")
		if audioPath != "" {
			mediaPaths = append(mediaPaths, storeMedia(audioPath, "audio.mp3"))
			if content != "" {
				content += "\n"
			}
			content += "[audio]"
		}
	}

	if message.Document != nil {
		docPath := c.downloadFile(ctx, message.Document.FileID, "")
		if docPath != "" {
			mediaPaths = append(mediaPaths, storeMedia(docPath, "document"))
			if content != "" {
				content += "\n"
			}
			content += "[file]"
		}
	}

	// What the sender typed, before the quoted message goes in front of it: the
	// control path needs it to tell "yes" typed as a reply from a long message.
	ownText := content

	// Prepend the quoted message before the empty check: a bare "yes" replying
	// to something is meaningful, and would otherwise be dropped here as empty.
	if message.ReplyToMessage != nil {
		quotedMedia := quotedTelegramMediaRefs(
			message.ReplyToMessage,
			func(fileID, ext, filename string) string {
				localPath := c.downloadFile(ctx, fileID, ext)
				if localPath == "" {
					return ""
				}
				return storeMedia(localPath, filename)
			},
		)
		if len(quotedMedia) > 0 {
			// Quoted media leads: it is the thing being referred to.
			mediaPaths = append(quotedMedia, mediaPaths...)
		}
		content = c.prependTelegramQuotedReply(content, message.ReplyToMessage, message.Quote)
	}

	if content == "" && len(mediaPaths) == 0 {
		return nil
	}

	if content == "" {
		content = "[media only]"
	}

	// In group chats, apply unified group trigger filtering
	if message.Chat.Type != "private" {
		isMentioned := c.isBotMentioned(message)
		if isMentioned {
			content = c.stripBotMention(content)
		}
		respond, cleaned := c.ShouldRespondInGroup(isMentioned, content)
		if !respond {
			return nil
		}
		content = cleaned
		if message.ReplyToMessage != nil {
			// The same trimming for the sender's own words; if it leaves nothing
			// to answer, there is no text for the control path.
			if isMentioned {
				ownText = c.stripBotMention(ownText)
			}
			if ok, own := c.ShouldRespondInGroup(isMentioned, ownText); ok {
				ownText = own
			} else {
				ownText = ""
			}
		}
	}

	// For forum topics, embed the thread ID as "chatID/threadID" so replies
	// route to the correct topic and each topic gets its own session.
	// Only forum groups (IsForum) are handled; regular group reply threads
	// must share one session per group.
	// (chatIDWithThread is shared with the callback path, so a tap on a button
	// in a topic comes back with the same id.)
	threadID := message.MessageThreadID
	compositeChatID := chatIDWithThread(message.Chat, threadID)

	logger.DebugCF("telegram", "Received message", map[string]any{
		"sender_id": sender.CanonicalID,
		"chat_id":   compositeChatID,
		"thread_id": threadID,
		"preview":   utils.Truncate(content, 50),
	})

	peerKind := "direct"
	peerID := fmt.Sprintf("%d", user.ID)
	if message.Chat.Type != "private" {
		peerKind = "group"
		peerID = compositeChatID
	}

	peer := bus.Peer{Kind: peerKind, ID: peerID}
	messageID := fmt.Sprintf("%d", message.MessageID)

	metadata := map[string]string{
		"user_id":    fmt.Sprintf("%d", user.ID),
		"username":   user.Username,
		"first_name": user.FirstName,
		"is_group":   fmt.Sprintf("%t", message.Chat.Type != "private"),
	}

	if message.ReplyToMessage != nil {
		metadata["reply_to_message_id"] = fmt.Sprintf("%d", message.ReplyToMessage.MessageID)
		// Hints for the control path; HandleMessage removes them before publishing.
		metadata[channels.MetaOwnText] = ownText
	}
	if message.ForwardOrigin != nil {
		metadata[channels.MetaForwarded] = "true"
	}

	// Set parent_peer metadata for per-topic agent binding.
	if message.Chat.IsForum && threadID != 0 {
		metadata["parent_peer_kind"] = "topic"
		metadata["parent_peer_id"] = fmt.Sprintf("%d", threadID)
	}

	c.HandleMessage(c.ctx,
		peer,
		messageID,
		platformID,
		compositeChatID,
		content,
		mediaPaths,
		metadata,
		sender,
	)
	return nil
}

// isPairCommand returns true if the message text is the /pair command.
func isPairCommand(text string) bool {
	t := strings.TrimSpace(text)
	// Match "/pair", "/pair@botname", "/pair some args"
	if !strings.HasPrefix(t, "/pair") {
		return false
	}
	rest := t[len("/pair"):]
	return rest == "" || rest[0] == ' ' || rest[0] == '@'
}

// handlePairCommand handles the /pair command for both approved and unknown users.
// Approved users receive a confirmation; unknown users receive their pairing code.
func (c *TelegramChannel) handlePairCommand(ctx context.Context, message *telego.Message, sender bus.SenderInfo) {
	// Check if sender is already approved (strict: empty list = not approved).
	approved := false
	for _, id := range c.config.Channels.Telegram.AllowFrom {
		if identity.MatchAllowed(sender, id) {
			approved = true
			break
		}
	}

	if approved {
		msg := tu.Message(tu.ID(message.Chat.ID), "You are already authorized. ✅")
		if _, err := c.bot.SendMessage(ctx, msg); err != nil {
			logger.ErrorCF("telegram", "Failed to send pair confirmation", map[string]any{"error": err.Error()})
		}
		return
	}

	if !c.config.Channels.Telegram.PairingEnabled {
		logger.DebugCF("telegram", "/pair used but pairing is disabled", map[string]any{
			"user_id": sender.PlatformID,
		})
		return
	}

	c.handlePairingRequest(ctx, message, sender)
}

// handlePairingRequest generates (or retrieves) a pairing code for an unknown
// Telegram DM sender and replies with instructions for the bot owner to approve.
func (c *TelegramChannel) handlePairingRequest(ctx context.Context, message *telego.Message, sender bus.SenderInfo) {
	storePath := filepath.Join(c.config.WorkspacePath(), "pairing", "requests.json")
	store := pairing.NewStore(storePath)

	req, isNew, err := store.Upsert(
		"telegram",
		sender.PlatformID,
		sender.Username,
		sender.DisplayName,
		message.Chat.ID,
	)
	if err != nil {
		logger.ErrorCF("telegram", "Failed to upsert pairing request", map[string]any{
			"user_id": sender.PlatformID,
			"error":   err.Error(),
		})
		return
	}

	logger.InfoCF("telegram", "Pairing request", map[string]any{
		"user_id": sender.PlatformID,
		"code":    req.Code,
		"is_new":  isNew,
	})

	text := fmt.Sprintf(
		"Access not configured.\n\nYour pairing code: <code>%s</code>\n\nShare this code with the bot owner to request access. The code expires in 2 hours.",
		req.Code,
	)
	msg := tu.Message(tu.ID(message.Chat.ID), text)
	msg.ParseMode = telego.ModeHTML
	if _, err := c.bot.SendMessage(ctx, msg); err != nil {
		logger.ErrorCF("telegram", "Failed to send pairing code message", map[string]any{
			"error": err.Error(),
		})
	}
}

func (c *TelegramChannel) downloadPhoto(ctx context.Context, fileID string) string {
	file, err := c.bot.GetFile(ctx, &telego.GetFileParams{FileID: fileID})
	if err != nil {
		logger.ErrorCF("telegram", "Failed to get photo file", map[string]any{
			"error": err.Error(),
		})
		return ""
	}

	return c.downloadFileWithInfo(file, ".jpg")
}

func (c *TelegramChannel) downloadFileWithInfo(file *telego.File, ext string) string {
	if file.FilePath == "" {
		return ""
	}

	// The URL has the bot token in it, so only the file's name is logged.
	url := c.bot.FileDownloadURL(file.FilePath)
	logger.DebugCF("telegram", "Downloading file", map[string]any{"file": filepath.Base(file.FilePath)})

	// Use FilePath as filename for better identification
	filename := file.FilePath + ext
	return utils.DownloadFile(url, filename, utils.DownloadOptions{
		LoggerPrefix: "telegram",
		Secret:       c.bot.Token(),
	})
}

func (c *TelegramChannel) downloadFile(ctx context.Context, fileID, ext string) string {
	file, err := c.bot.GetFile(ctx, &telego.GetFileParams{FileID: fileID})
	if err != nil {
		logger.ErrorCF("telegram", "Failed to get file", map[string]any{
			"error": err.Error(),
		})
		return ""
	}

	return c.downloadFileWithInfo(file, ext)
}

// parseTelegramChatID splits "chatID/threadID" into its components.
// Returns threadID=0 when no "/" is present (non-forum messages).
func parseTelegramChatID(chatID string) (int64, int, error) {
	idx := strings.Index(chatID, "/")
	if idx == -1 {
		cid, err := strconv.ParseInt(chatID, 10, 64)
		return cid, 0, err
	}
	cid, err := strconv.ParseInt(chatID[:idx], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	tid, err := strconv.Atoi(chatID[idx+1:])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid thread ID in chat ID %q: %w", chatID, err)
	}
	return cid, tid, nil
}

func markdownToTelegramHTML(text string) string {
	if text == "" {
		return ""
	}

	codeBlocks := extractCodeBlocks(text)
	text = codeBlocks.text

	// Quoted lines ("> text", the form attention gives text that came from outside, such
	// as an alert's note or a news summary) become a blockquote whose content is only
	// HTML-escaped. They leave the text here, before any markdown pass, so that a quote
	// cannot make a bold run, a link or a code span out of what it says.
	quotes := extractBlockquotes(text)
	text = quotes.text

	inlineCodes := extractInlineCodes(text)
	text = inlineCodes.text

	text = reHeading.ReplaceAllString(text, "$1")

	// Extract markdown links and raw URLs to placeholders BEFORE markdown
	// processing so bold/italic regexes cannot corrupt URL characters (e.g.
	// underscores in OAuth query params). Links first, so URLs inside
	// [label](url) are not double-captured as raw URLs (upstream 34b9d5d6f).
	links := extractLinks(text)
	text = links.text

	rawURLs := extractRawURLs(text)
	text = rawURLs.text

	text = escapeHTML(text)

	text = reBoldStar.ReplaceAllString(text, "<b>$1</b>")

	text = reBoldUnder.ReplaceAllString(text, "<b>$1</b>")

	text = reItalic.ReplaceAllStringFunc(text, func(s string) string {
		match := reItalic.FindStringSubmatch(s)
		if len(match) < 2 {
			return s
		}
		return "<i>" + match[1] + "</i>"
	})

	text = reStrike.ReplaceAllString(text, "<s>$1</s>")

	text = reListItem.ReplaceAllString(text, "• ")

	// Before the code placeholders: a quote that held a code block's placeholder gets it
	// back as code like any other text.
	for i, q := range quotes.quotes {
		text = strings.ReplaceAll(text, fmt.Sprintf("\x00BQ%d\x00", i), "<blockquote>"+escapeHTML(q)+"</blockquote>")
	}

	for i, lnk := range links.links {
		label := escapeHTML(lnk[0])
		url := escapeHTMLAttr(lnk[1])
		text = strings.ReplaceAll(text, fmt.Sprintf("\x00LK%d\x00", i), fmt.Sprintf(`<a href="%s">%s</a>`, url, label))
	}

	for i, rawURL := range rawURLs.urls {
		escaped := escapeHTML(rawURL)
		text = strings.ReplaceAll(
			text,
			fmt.Sprintf("\x00RU%d\x00", i),
			fmt.Sprintf(`<a href="%s">%s</a>`, escapeHTMLAttr(rawURL), escaped),
		)
	}

	for i, code := range inlineCodes.codes {
		escaped := escapeHTML(code)
		text = strings.ReplaceAll(text, fmt.Sprintf("\x00IC%d\x00", i), fmt.Sprintf("<code>%s</code>", escaped))
	}

	for i, code := range codeBlocks.codes {
		escaped := escapeHTML(code)
		text = strings.ReplaceAll(
			text,
			fmt.Sprintf("\x00CB%d\x00", i),
			fmt.Sprintf("<pre><code>%s</code></pre>", escaped),
		)
	}

	return text
}

type codeBlockMatch struct {
	text  string
	codes []string
}

func extractCodeBlocks(text string) codeBlockMatch {
	matches := reCodeBlock.FindAllStringSubmatch(text, -1)

	codes := make([]string, 0, len(matches))
	for _, match := range matches {
		codes = append(codes, match[1])
	}

	i := 0
	text = reCodeBlock.ReplaceAllStringFunc(text, func(m string) string {
		placeholder := fmt.Sprintf("\x00CB%d\x00", i)
		i++
		return placeholder
	})

	return codeBlockMatch{text: text, codes: codes}
}

type blockquoteMatch struct {
	text   string
	quotes []string
}

// extractBlockquotes replaces each run of consecutive "> " lines with a placeholder line
// and keeps the lines' text, without the marker, joined by newlines.
func extractBlockquotes(text string) blockquoteMatch {
	if !strings.Contains(text, ">") {
		return blockquoteMatch{text: text}
	}
	var out, run, quotes []string
	flush := func() {
		if len(run) == 0 {
			return
		}
		out = append(out, fmt.Sprintf("\x00BQ%d\x00", len(quotes)))
		quotes = append(quotes, strings.Join(run, "\n"))
		run = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if m := reQuoteLine.FindStringSubmatch(line); m != nil {
			run = append(run, m[1])
			continue
		}
		flush()
		out = append(out, line)
	}
	flush()
	return blockquoteMatch{text: strings.Join(out, "\n"), quotes: quotes}
}

type inlineCodeMatch struct {
	text  string
	codes []string
}

func extractInlineCodes(text string) inlineCodeMatch {
	matches := reInlineCode.FindAllStringSubmatch(text, -1)

	codes := make([]string, 0, len(matches))
	for _, match := range matches {
		codes = append(codes, match[1])
	}

	i := 0
	text = reInlineCode.ReplaceAllStringFunc(text, func(m string) string {
		placeholder := fmt.Sprintf("\x00IC%d\x00", i)
		i++
		return placeholder
	})

	return inlineCodeMatch{text: text, codes: codes}
}

func escapeHTML(text string) string {
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return text
}

// escapeHTMLAttr escapes a string for safe use inside an HTML attribute value
// (e.g. an <a href="..."> URL), including quotes that escapeHTML leaves intact.
func escapeHTMLAttr(text string) string {
	return html.EscapeString(text)
}

type linkMatch struct {
	text  string
	links [][2]string // [label, url]
}

// extractLinks replaces markdown links [label](url) with \x00LK%d\x00 placeholders
// so later markdown/escape passes cannot corrupt the URL; the originals are
// restored (with the URL HTML-attr-escaped) after formatting.
func extractLinks(text string) linkMatch {
	matches := reLink.FindAllStringSubmatch(text, -1)

	extracted := make([][2]string, 0, len(matches))
	for _, match := range matches {
		extracted = append(extracted, [2]string{match[1], match[2]})
	}

	i := 0
	text = reLink.ReplaceAllStringFunc(text, func(m string) string {
		placeholder := fmt.Sprintf("\x00LK%d\x00", i)
		i++
		return placeholder
	})

	return linkMatch{text: text, links: extracted}
}

type rawURLMatch struct {
	text string
	urls []string
}

// extractRawURLs replaces bare http(s) URLs with \x00RU%d\x00 placeholders so
// markdown formatting does not mangle URL characters (e.g. underscores in OAuth
// query params); restored as clickable links afterwards.
func extractRawURLs(text string) rawURLMatch {
	matches := reRawURL.FindAllString(text, -1)

	urls := make([]string, 0, len(matches))
	urls = append(urls, matches...)

	i := 0
	text = reRawURL.ReplaceAllStringFunc(text, func(string) string {
		placeholder := fmt.Sprintf("\x00RU%d\x00", i)
		i++
		return placeholder
	})

	return rawURLMatch{text: text, urls: urls}
}

// isBotMentioned checks if the bot is mentioned in the message via entities.
func (c *TelegramChannel) isBotMentioned(message *telego.Message) bool {
	text, entities := telegramEntityTextAndList(message)
	if text == "" || len(entities) == 0 {
		return false
	}

	runes := []rune(text)
	botUsername := ""
	if me := c.me.Load(); me != nil {
		botUsername = me.username
	} else if namesSomeone(runes, entities) {
		// Still unknown after this: not treated as addressed to the bot.
		if me = c.lookupIdentity(); me != nil {
			botUsername = me.username
		}
	}

	for _, entity := range entities {
		entityText, ok := telegramEntityText(runes, entity)
		if !ok {
			continue
		}

		switch entity.Type {
		case telego.EntityTypeMention:
			if botUsername != "" && strings.EqualFold(entityText, "@"+botUsername) {
				return true
			}
		case telego.EntityTypeTextMention:
			if botUsername != "" && entity.User != nil && strings.EqualFold(entity.User.Username, botUsername) {
				return true
			}
		case telego.EntityTypeBotCommand:
			if isBotCommandEntityForThisBot(entityText, botUsername) {
				return true
			}
		}
	}
	return false
}

// namesSomeone reports whether telling if a message is for this bot takes the
// bot's username: it mentions a user, or has a command with an @name.
func namesSomeone(runes []rune, entities []telego.MessageEntity) bool {
	for _, entity := range entities {
		switch entity.Type {
		case telego.EntityTypeMention, telego.EntityTypeTextMention:
			return true
		case telego.EntityTypeBotCommand:
			if text, ok := telegramEntityText(runes, entity); ok && strings.Contains(text, "@") {
				return true
			}
		}
	}
	return false
}

func telegramEntityTextAndList(message *telego.Message) (string, []telego.MessageEntity) {
	if message.Text != "" {
		return message.Text, message.Entities
	}
	return message.Caption, message.CaptionEntities
}

func telegramEntityText(runes []rune, entity telego.MessageEntity) (string, bool) {
	if entity.Offset < 0 || entity.Length <= 0 {
		return "", false
	}
	end := entity.Offset + entity.Length
	if entity.Offset >= len(runes) || end > len(runes) {
		return "", false
	}
	return string(runes[entity.Offset:end]), true
}

func isBotCommandEntityForThisBot(entityText, botUsername string) bool {
	if !strings.HasPrefix(entityText, "/") {
		return false
	}
	command := strings.TrimPrefix(entityText, "/")
	if command == "" {
		return false
	}

	at := strings.IndexRune(command, '@')
	if at == -1 {
		// A bare /command delivered to this bot is intended for this bot.
		return true
	}

	mentionUsername := command[at+1:]
	if mentionUsername == "" || botUsername == "" {
		return false
	}
	return strings.EqualFold(mentionUsername, botUsername)
}

// stripBotMention removes the @bot mention from the content.
func (c *TelegramChannel) stripBotMention(content string) string {
	me := c.me.Load()
	if me == nil || me.username == "" {
		return content
	}
	botUsername := me.username
	// Case-insensitive replacement
	re := regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(botUsername))
	content = re.ReplaceAllString(content, "")
	return strings.TrimSpace(content)
}

// --- Quoted replies -------------------------------------------------------
//
// A Telegram reply carries the message it answers, but without this the agent
// saw only the new text. "yes, do that" with no idea what "that" was is not a
// prompt anything can act on. The quoted message is prepended as labelled
// context, and any audio it carried is attached so the agent can hear what is
// being referred to rather than only being told it exists.

func (c *TelegramChannel) prependTelegramQuotedReply(content string, reply *telego.Message, quote *telego.TextQuote) string {
	quoted := strings.TrimSpace(sanitizeQuotedBody(telegramQuotedContent(reply, quote)))
	if quoted == "" {
		return content
	}

	author := sanitizeQuotedAuthor(telegramQuotedAuthor(reply))
	role := c.telegramQuotedRole(reply)
	label := fmt.Sprintf("[quoted %s message from %s]", role, author)
	if !c.telegramQuotedSenderAllowed(reply) {
		// The replying (allowed) user chose to reference this message, so it is
		// not dropped -- but the agent must be told the attribution is
		// untrusted, since it did not come from a permitted sender.
		label = fmt.Sprintf("[quoted %s message from %s (not an allowed sender)]", role, author)
	}
	if strings.TrimSpace(content) == "" {
		return fmt.Sprintf("%s: %s", label, quoted)
	}
	return fmt.Sprintf("%s: %s\n\n%s", label, quoted, content)
}

// telegramQuotedSenderAllowed reports whether the sender of a quoted message
// would itself be permitted to send messages to this channel, using the same
// AllowFrom logic applied to inbound senders.
func (c *TelegramChannel) telegramQuotedSenderAllowed(message *telego.Message) bool {
	if message == nil {
		return true
	}
	if message.From == nil {
		// No identifiable user: a channel post (SenderChat) or an anonymous
		// group admin. This is the *least* verifiable sender class, so it is
		// flagged rather than rendered with the same trusted-looking plain
		// label a known, permitted user gets.
		return message.SenderChat == nil
	}
	if c == nil || c.BaseChannel == nil {
		return true
	}

	platformID := fmt.Sprintf("%d", message.From.ID)
	sender := bus.SenderInfo{
		Platform:    "telegram",
		PlatformID:  platformID,
		CanonicalID: identity.BuildCanonicalID("telegram", platformID),
		Username:    message.From.Username,
		DisplayName: message.From.FirstName,
	}
	return c.IsAllowedSender(sender)
}

// maxQuotedAuthorRunes caps the sanitised author label. This is display
// context for the agent, not a place for an attacker-controlled first name to
// smuggle an arbitrarily long payload.
const maxQuotedAuthorRunes = 64

// maxQuotedBodyRunes caps the sanitised quoted body. Documented cap: quoted
// content beyond this length is truncated with quotedBodyTruncationMarker.
const maxQuotedBodyRunes = 2000

const quotedBodyTruncationMarker = "…"

// quotedAuthorStructural strips characters that could forge a second
// "[quoted ... from ...]:" attribution boundary inside the author field.
var quotedAuthorStructural = regexp.MustCompile(`[\[\]:]`)

// sanitizeQuotedAuthor strips characters that could forge a fake "[quoted ...]"
// boundary or inject control characters, collapses whitespace (including
// Unicode line/paragraph separators, not just ASCII space), and caps length.
// Uses unicode.IsControl/IsSpace rather than an ASCII byte-range regex so C1
// controls (e.g. U+0085 NEL) and Unicode space separators are also caught.
func sanitizeQuotedAuthor(author string) string {
	cleaned := quotedAuthorStructural.ReplaceAllString(author, "")

	var b strings.Builder
	prevSpace := false
	for _, r := range cleaned {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteRune(' ')
			}
			prevSpace = true
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	cleaned = strings.TrimSpace(b.String())
	if cleaned == "" {
		return "unknown"
	}

	runes := []rune(cleaned)
	if len(runes) > maxQuotedAuthorRunes {
		cleaned = string(runes[:maxQuotedAuthorRunes])
	}
	return cleaned
}

// sanitizeQuotedBody strips control characters (keeping newline/tab, which
// are normal message formatting) and caps the body at maxQuotedBodyRunes.
// Uses unicode.IsControl rather than an ASCII byte-range regex so C1 controls
// (e.g. U+0085 NEL) are also stripped, not just the C0 block.
func sanitizeQuotedBody(body string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, body)

	runes := []rune(cleaned)
	if len(runes) > maxQuotedBodyRunes {
		cleaned = string(runes[:maxQuotedBodyRunes]) + quotedBodyTruncationMarker
	}
	return cleaned
}

func (c *TelegramChannel) telegramQuotedRole(message *telego.Message) string {
	if message == nil {
		return "unknown"
	}

	if message.From != nil {
		if !message.From.IsBot {
			return "user"
		}
		if c.isOwnBotUser(message.From) {
			return "assistant"
		}
		return "bot"
	}

	if message.SenderChat != nil {
		return "chat"
	}

	return "unknown"
}

func (c *TelegramChannel) isOwnBotUser(user *telego.User) bool {
	if c == nil || c.bot == nil || user == nil || !user.IsBot {
		return false
	}

	// This also runs for private chats, which must not wait for getMe.
	me := c.me.Load()
	if me == nil {
		botID := tokenBotID(c.bot.Token())
		return botID != 0 && user.ID == botID
	}
	if me.id != 0 && user.ID == me.id {
		return true
	}

	botUsername := strings.TrimPrefix(strings.TrimSpace(me.username), "@")
	if botUsername == "" {
		return false
	}
	return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(user.Username), "@"), botUsername)
}

func telegramQuotedAuthor(message *telego.Message) string {
	if message == nil || message.From == nil {
		return "unknown"
	}
	if username := strings.TrimSpace(message.From.Username); username != "" {
		return username
	}
	if firstName := strings.TrimSpace(message.From.FirstName); firstName != "" {
		return firstName
	}
	return "unknown"
}

// telegramQuotedContent builds the quoted body for a reply. When the replying
// message carries a Quote (the user's highlighted excerpt of the original,
// telego's Message.Quote), that excerpt is used in place of the full message
// text/caption -- it is what the user actually pointed at. Any media on the
// original message is still noted, since a partial text excerpt does not
// mean the attached photo/voice/etc. stopped being relevant.
func telegramQuotedContent(message *telego.Message, quote *telego.TextQuote) string {
	if message == nil {
		return ""
	}

	var parts []string
	if quote != nil {
		if text := strings.TrimSpace(quote.Text); text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) == 0 {
		if text := strings.TrimSpace(message.Text); text != "" {
			parts = append(parts, text)
		}
		if caption := strings.TrimSpace(message.Caption); caption != "" {
			parts = append(parts, caption)
		}
	}
	switch {
	case len(message.Photo) > 0:
		parts = append(parts, "[image: photo]")
	}
	switch {
	case message.Voice != nil:
		parts = append(parts, "[voice]")
	case message.Audio != nil:
		parts = append(parts, "[audio]")
	}
	if message.Document != nil {
		parts = append(parts, "[file]")
	}

	return strings.Join(parts, "\n")
}

func quotedTelegramMediaRefs(
	message *telego.Message,
	resolve func(fileID, ext, filename string) string,
) []string {
	if message == nil || resolve == nil {
		return nil
	}

	var refs []string
	if message.Voice != nil {
		if ref := resolve(message.Voice.FileID, ".ogg", "voice.ogg"); ref != "" {
			refs = append(refs, ref)
		}
	}
	if message.Audio != nil {
		if ref := resolve(message.Audio.FileID, ".mp3", "audio.mp3"); ref != "" {
			refs = append(refs, ref)
		}
	}
	return refs
}
