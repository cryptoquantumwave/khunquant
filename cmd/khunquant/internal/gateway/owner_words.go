package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// tellOwnerTimeout bounds one delivery, whatever the words took.
const tellOwnerTimeout = 90 * time.Second

// tellOwner delivers n to the owner, in the words of whoever writes it, and reports whether it
// went out. m is n as a message, without its text and its chat. Whatever the agent writes goes
// into the session marked as the model's, above n.SessionBody where n has one.
//
// waiting is for a caller that is a step of the workflow engine, whose workers are few: one of
// them at a time waits for the agent's words, and what comes meanwhile is written by code. All
// kinds of workflow share one lock. Nil has the caller wait for its turn.
func tellOwner(ctx context.Context, ns *notify.Service, desk *wording.Desk, waiting *sync.Mutex, n notify.Notification, m wording.Message) bool {
	if m.Text = n.Body; n.Title != "" {
		m.Text = n.Title
		if n.Body != "" {
			m.Text += "\n\n" + n.Body
		}
	}
	route, _ := ns.OwnerRoute()
	m.Channel, m.ChatID = route.Channel, route.ChatID
	w := writeOneAtATime(ctx, desk, waiting, m)
	if w.Words != "" {
		session := attention.SessionNoteMark + w.Text
		if n.SessionBody != nil {
			session = attention.SessionNoteMark + w.Words + "\n\n" + *n.SessionBody
		}
		n.Title, n.Body, n.SessionBody = "", w.Text, &session
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tellOwnerTimeout)
	defer cancel()
	res, err := ns.Deliver(ctx, n)
	if err != nil || !res.Delivered {
		return false
	}
	desk.Sent(w, m.Kind)
	return true
}

func writeOneAtATime(ctx context.Context, desk *wording.Desk, waiting *sync.Mutex, m wording.Message) wording.Written {
	if waiting != nil && !m.AtOnce {
		if m.AtOnce = !waiting.TryLock(); !m.AtOnce {
			defer waiting.Unlock()
		}
	}
	w, _ := desk.Write(ctx, m) // it always has a text
	return w
}

// workflowWords is the lock the workflows of every generation share for tellOwner.
func (r *sharedResources) workflowWords() *sync.Mutex {
	if r == nil {
		return &sync.Mutex{}
	}
	return &r.flowWords
}
