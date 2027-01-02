package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/notify/notifytest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
)

type defaultProfile struct{}

func (defaultProfile) Profile(context.Context) (intent.Profile, error) {
	p := intent.DefaultProfile()
	p.Timezone = "Asia/Bangkok"
	return p, nil
}

// deliveredDigest queues cands one evening and returns what the next morning's digest sends
// the owner and writes in the session, through the gateway's deliverer and the real notify
// service.
func deliveredDigest(t *testing.T, cands ...proactive.Candidate) (sent, session string) {
	t.Helper()
	ctx := context.Background()
	clk := perceptiontest.NewClock(time.Date(2026, 3, 10, 19, 0, 0, 0, sweepBKK))
	cfg := config.DefaultConfig()
	cfg.Proactive.Enabled = true
	cfg.Proactive.Owner = config.OwnerConfig{Channel: "telegram", ChatID: "1001", SenderID: "telegram:1001"}
	sender, appender := &notifytest.Sender{}, &notifytest.Appender{}
	svc, err := notify.New(cfg, sender, appender, sqlitextest.Open(t), "main", clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	gov, err := attention.New(sqlitextest.Open(t), defaultProfile{},
		config.AttentionConfig{Mode: config.ProactiveModeLive, Digest: true, DedupWindowHours: 24},
		config.ProactiveModeLive, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	ob := attention.NewOutbox(gov, attentionDeliverer{svc: svc}, 0, clk.Now)
	for _, c := range cands {
		d, err := ob.Submit(ctx, attention.Item{Candidate: c})
		if err != nil || d.Disposition != proactive.DispDigest {
			t.Fatalf("Submit: %+v %v", d, err)
		}
	}
	clk.Advance(13 * time.Hour)
	if err := ob.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// The session copy is written on its own goroutine.
	for end := time.Now().Add(5 * time.Second); len(appender.Appends()) == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	msgs, appends := sender.Sent(), appender.Appends()
	if len(msgs) != 1 || len(appends) != 1 {
		t.Fatalf("%d sent, %d in the session", len(msgs), len(appends))
	}
	return msgs[0].Content, appends[0].Content
}

// A full digest of news with the longest quotes the trigger writes is delivered whole: every
// line, and every quote that is shown, uncut.
func TestDigest_AFullOneOfNewsIsDeliveredWhole(t *testing.T) {
	const items = 12
	var cands []proactive.Candidate
	var quotes [][]string
	for i := range items {
		asset := fmt.Sprintf("AS%02d", i)
		link := func(site string) string {
			l := site + " https://" + site + "/" + asset
			return l + strings.Repeat("p", 110-len(l))
		}
		q := []string{"รายงานโดย 2 แหล่งข่าว " + asset, asset + strings.Repeat("ข่าว", 49), link("a-news.com"), link("b-wire.org")}
		quotes = append(quotes, q)
		cands = append(cands, proactive.Candidate{
			TriggerID: "news_relevant:b", DedupKey: "news_relevant:" + asset + ":other:down", Subject: asset,
			Severity: proactive.SeverityInfo, Salience: 1 - float64(i)/100, Trust: proactive.TrustUntrusted,
			Title: "ข่าวเกี่ยวกับ " + asset + ": เหตุการณ์ ซึ่งดูเป็นลบ (ผลกระทบปานกลาง) ครับ", Quote: strings.Join(q, "\n"),
		})
	}
	sent, session := deliveredDigest(t, cands...)
	if strings.HasSuffix(sent, "…") || utf8.RuneCountInString(sent) > 4000 {
		t.Errorf("cut or too long (%d):\n%s", utf8.RuneCountInString(sent), sent)
	}
	shown := 0
	for i, q := range quotes {
		if !strings.Contains(sent, fmt.Sprintf("AS%02d: เหตุการณ์", i)) {
			t.Errorf("line %d is lost:\n%s", i, sent)
		}
		if strings.Contains(sent, "  > "+strings.Join(q, "\n  > ")) {
			shown++
		} else if strings.Contains(sent, q[0]) {
			t.Errorf("quote %d is there in part:\n%s", i, sent)
		}
	}
	if shown == 0 {
		t.Errorf("no quote:\n%s", sent)
	}
	if strings.Contains(session, "a-news.com") || !strings.Contains(session, attention.SessionWithheld) {
		t.Errorf("session:\n%s", session)
	}
}
