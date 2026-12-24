package telegram

import (
	"fmt"
	"testing"

	"github.com/mymmrac/telego"
	"github.com/stretchr/testify/assert"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
)

// One batch from several chats: the handlers run side by side.
func TestHandlersRunInParallel(t *testing.T) {
	const groups = 12
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		if method != "getUpdates" {
			return quietAnswer(method, n, body)
		}
		if n > 1 {
			return nil, false
		}
		var batch []any
		for i := 1; i <= groups; i++ {
			u := groupUpdate(i, "@testbot hello",
				telego.MessageEntity{Type: telego.EntityTypeMention, Offset: 0, Length: 8})
			u.Message.Chat.ID = int64(-100 - i)
			u.Message.ReplyToMessage = &telego.Message{
				MessageID: 900, Text: "earlier",
				From: &telego.User{ID: 1234567890, IsBot: true, FirstName: "b"},
			}
			batch = append(batch, u)
		}
		private := groupUpdate(groups+1, "hi")
		private.Message.Chat = telego.Chat{ID: 7, Type: "private"}
		pair := groupUpdate(groups+2, "/pair")
		pair.Message.Chat = telego.Chat{ID: 7, Type: "private"}
		return append(batch, private, pair), true
	})
	messageBus := bus.NewMessageBus()
	startFastChannel(t, f.URL, messageBus, nil)

	seen := map[string]bool{}
	for range groups + 1 {
		seen[inbound(t, messageBus).ChatID] = true
	}
	for i := 1; i <= groups; i++ {
		assert.True(t, seen[fmt.Sprint(-100-i)], "group %d", i)
	}
	assert.True(t, seen["7"])
}
