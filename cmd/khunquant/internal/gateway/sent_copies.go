package gateway

import (
	"sync"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// maxWaitingCopies bounds what is kept while no notify service runs.
const maxWaitingCopies = 64

// sentCopies has what code sent to a chat written into that chat's session, so that the
// model knows of it on the next turn there. The writing, and the rule of which chats have a
// session here, are notify.Service.RecordSent's; this is what outlives a generation of
// that service. Scheduled jobs start before it is built and stop after it, so a message
// sent in between waits for the next one. The zero value is ready, a nil one does nothing.
type sentCopies struct {
	mu      sync.Mutex
	svc     *notify.Service
	off     bool // the running generation has no service: delivery is off
	waiting []sentCopy
	// unmarked are the messages that were sent and copied but could not be marked told:
	// they are sent again, and copied no second time.
	unmarked map[string]struct{}
}

type sentCopy struct{ channel, chatID, text string }

// add has a message that was sent written into its chat's session. A key names a message
// that is sent again until its sender has marked it told, which settled reports.
func (c *sentCopies) add(key, channel, chatID, text string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if key != "" {
		if _, again := c.unmarked[key]; again {
			return
		}
		if c.unmarked == nil {
			c.unmarked = map[string]struct{}{}
		}
		c.unmarked[key] = struct{}{}
	}
	switch {
	case c.svc != nil:
		c.svc.RecordSent(channel, chatID, text) // does not wait
	case c.off:
	case len(c.waiting) >= maxWaitingCopies:
		logger.WarnCF("gateway", "Too many messages wait for the notify service; one is not added to its chat's session", nil)
	default:
		c.waiting = append(c.waiting, sentCopy{channel, chatID, text})
	}
}

// sent is add for a message that is not sent again, with the agent's words marked as such.
func (c *sentCopies) sent(m wording.Message, w wording.Written) {
	text := w.Text
	if w.Words != "" {
		text = attention.SessionNoteMark + text
	}
	c.add("", m.Channel, m.ChatID, text)
}

// settled says that the message named key was marked told and is not sent again.
func (c *sentCopies) settled(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.unmarked, key)
}

// attach sets the service that writes, nil when this generation has none, and hands it
// what waited.
func (c *sentCopies) attach(svc *notify.Service) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.svc, c.off = svc, svc == nil
	for _, w := range c.waiting {
		svc.RecordSent(w.channel, w.chatID, w.text)
	}
	c.waiting = nil
}

// detach lets go of a service that is about to stop.
func (c *sentCopies) detach() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.svc, c.off = nil, false
}
