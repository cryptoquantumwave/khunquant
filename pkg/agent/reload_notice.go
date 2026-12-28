package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// ErrSettingsReload is the cause of a turn's cancellation when a settings reload ended it.
var ErrSettingsReload = errors.New("the settings were reloaded")

// It does not say that nothing was done: the turn may already have placed an order.
const (
	reloadNoticeThai = "มีการเปลี่ยนการตั้งค่าระหว่างที่กำลังตอบ คำถามล่าสุดเลยถูกหยุดก่อนตอบเสร็จ " +
		"ถ้าสั่งให้ทำรายการอะไรไว้ ช่วยเช็กก่อนว่าทำไปแล้วหรือยัง แล้วถามใหม่ได้เลย"
	reloadNoticeEnglish = "The settings were changed while I was answering, so your last question was stopped " +
		"before the answer was finished. If you asked me to do something, please check whether it was " +
		"already done, then ask again."
)

// reloadHold keeps what a turn has to say while the channels are being rebuilt. It lives
// on the loop, which outlives the services of one reload.
type reloadHold struct {
	mu      sync.Mutex
	holding bool
	pending []bus.OutboundMessage
}

// HoldReloadMessages is called before the services stop for a reload.
func (al *AgentLoop) HoldReloadMessages() {
	al.reload.mu.Lock()
	defer al.reload.mu.Unlock()
	al.reload.holding = true
}

// ReleaseReloadMessages is called once the services are back, and sends what was held.
func (al *AgentLoop) ReleaseReloadMessages() {
	al.reload.mu.Lock()
	pending := al.reload.pending
	al.reload.pending, al.reload.holding = nil, false
	al.reload.mu.Unlock()
	for _, msg := range pending {
		al.publishAfterReload(msg)
	}
}

// sendAfterReload sends msg now, or after the reload in progress. A turn that was slow
// to stop gets here after the release and is sent at once.
func (al *AgentLoop) sendAfterReload(msg bus.OutboundMessage) {
	al.reload.mu.Lock()
	holding := al.reload.holding
	if holding {
		al.reload.pending = append(al.reload.pending, msg)
	}
	al.reload.mu.Unlock()
	if !holding {
		al.publishAfterReload(msg)
	}
}

// publishAfterReload publishes on its own context: the turn's is cancelled.
func (al *AgentLoop) publishAfterReload(msg bus.OutboundMessage) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := al.bus.PublishOutbound(ctx, msg); err != nil {
		logger.WarnCF("agent", "Could not tell the chat about a turn a reload stopped",
			map[string]any{"channel": msg.Channel, "error": err.Error()})
	}
}

// cutByReload reports whether a settings reload is what ended the turn. A turn cancelled
// at its model call carries its own cause, so that one /stop ended first stays with /stop.
func cutByReload(ctx context.Context, err error) bool {
	if errors.Is(err, errTurnCancelled) {
		return errors.Is(err, ErrSettingsReload)
	}
	return errors.Is(context.Cause(ctx), ErrSettingsReload)
}

// reloadNotice is the notice in the language the person of this chat writes in.
func (al *AgentLoop) reloadNotice(msg bus.InboundMessage) string {
	texts, err := al.UserTexts(al.inboundSpec(msg).Session)
	if err != nil {
		texts = nil
	}
	if intent.ChatLanguage(append(texts, msg.Content)) == intent.LanguageThai {
		return reloadNoticeThai
	}
	return reloadNoticeEnglish
}
