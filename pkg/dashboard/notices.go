package dashboard

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Bounds of RecentNotices.
const (
	// NoticeDays is how far back it looks.
	NoticeDays = 30
	// maxNoticeRows is how many decisions one call reads.
	maxNoticeRows  = 500
	maxNoticeTitle = 120
	// sendingFor is how long a decided message is taken to be on its way: an ordinary one
	// is given up within it.
	sendingFor = 10 * time.Minute
)

// Notice is one thing the assistant noticed and what became of it, in words. Title may be
// written by a model or come from outside; every other word is written here.
type Notice struct {
	At      time.Time // when it was decided, in the owner's zone
	SentAt  time.Time // when the owner was sent it, zero if not
	Kind    string
	Title   string
	Outcome string
	Why     string // "" when there is nothing to add
	// Repeats is how many earlier notices of the same thing had the same outcome, and
	// Since when the first of them was. Only notices that were not sent are put together.
	Repeats int
	Since   time.Time
}

// NoticeFilter selects notices.
type NoticeFilter struct {
	// Asset keeps the notices about one asset ("BTC", or a symbol such as "BTC/USDT"):
	// by the asset recorded with them, or as a word of the title.
	Asset string
	Limit int
	// NoDigest says that the daily digest is switched off.
	NoDigest bool
}

// RecentNotices returns what the owner was told, or was not and why, in the last
// NoticeDays, newest first, at most f.Limit of them, and whether there are more. It is a
// projection like Interventions, and leaves out what that one shows of a mandated buy
// falling due: that starts an order and is not a notice.
func (r *Reader) RecentNotices(ctx context.Context, f NoticeFilter) (out []Notice, more bool, err error) {
	if f.Limit <= 0 || f.Limit > MaxLimit {
		return nil, false, badf("limit is 1 to %d", MaxLimit)
	}
	asset := assetOf(f.Asset)
	if asset == "" && strings.TrimSpace(f.Asset) != "" {
		return nil, false, badf("an asset is named by its ticker, such as BTC")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if ok, err := r.hasTable(ctx, "attention_decisions"); err != nil || !ok {
		return nil, false, err
	}
	now := r.now()
	const title = `CASE WHEN json_valid(candidate_json) THEN json_extract(candidate_json, '$.Title') END`
	where := `at_ms >= ? AND substr(trigger_id, 1, 8) <> 'dca_due:'`
	args := []any{now.AddDate(0, 0, -NoticeDays).UnixMilli()}
	if asset != "" {
		where += ` AND (base_asset = ? OR instr(upper(` + title + `), ?) > 0)`
		args = append(args, asset, asset)
	}
	rows, err := r.DB.QueryContext(ctx,
		`SELECT at_ms, dedup_key, trigger_id, disposition, reason, shadow, delivered, delivered_at_ms, COALESCE(base_asset, ''), `+title+`,
		        CASE WHEN json_valid(candidate_json) THEN COALESCE(json_extract(candidate_json, '$.OwnerRequested'), 0) ELSE 0 END
		   FROM attention_decisions WHERE `+where+` ORDER BY at_ms DESC, rowid DESC LIMIT ?`, append(args, maxNoticeRows)...)
	if err != nil {
		return nil, false, fmt.Errorf("dashboard: read notices: %w", err)
	}
	defer rows.Close()
	loc := r.loc(ctx)
	unsent := map[string]int{} // what was not sent -> its place in out, -1 past the limit
	read := 0
	for rows.Next() {
		read++
		var (
			d          noticeRow
			key, trig  string
			base       string
			text       sql.NullString
			at         int64
			settledAt  sql.NullInt64
			ownerAlert bool
		)
		if err := rows.Scan(&at, &key, &trig, &d.disposition, &d.reason, &d.shadow, &d.delivered, &settledAt, &base, &text, &ownerAlert); err != nil {
			return nil, false, fmt.Errorf("dashboard: read notices: %w", err)
		}
		if asset != "" && base != asset && !slices.Contains(words(text.String), asset) {
			continue
		}
		d.age, d.settled = now.Sub(time.UnixMilli(at)), settledAt.Valid
		d.noDigest, d.ownerAlert = f.NoDigest, ownerAlert
		n := Notice{At: time.UnixMilli(at).In(loc), Kind: noticeKind(trig), Title: clip(cleanLine(text.String), maxNoticeTitle)}
		n.Outcome, n.Why = d.words()
		if d.delivered && settledAt.Valid {
			n.SentAt = time.UnixMilli(settledAt.Int64).In(loc)
		}
		if !d.delivered {
			id := key + "\x00" + n.Outcome + "\x00" + n.Why
			i, seen := unsent[id]
			if seen {
				if i >= 0 {
					out[i].Repeats++
					out[i].Since = n.At
				}
				continue
			}
			unsent[id] = -1
			if len(out) < f.Limit {
				unsent[id] = len(out)
			}
		}
		if len(out) >= f.Limit {
			more = true
			continue
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("dashboard: read notices: %w", err)
	}
	return out, more || read == maxNoticeRows, nil
}

// assetOf is the upper-case base asset of "btc", "BTC/USDT", "BTC-USDT" and the like.
func assetOf(s string) string {
	if w := words(s); len(w) > 0 {
		return w[0]
	}
	return ""
}

// words are the runs of ASCII letters and digits in s, in upper case: Thai puts no space
// between a symbol and the word after it.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToUpper(s), func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// noticeRow is what the outcome of a decision is worded from.
type noticeRow struct {
	disposition, reason string
	shadow, delivered   bool
	settled             bool // delivered, or its send given up
	age                 time.Duration
	noDigest            bool
	ownerAlert          bool
}

const reasonUnknown = "for a reason this list has no words for"

// words says what became of the notice and why. No word is copied from the row: a reason
// can end in the key of another notice.
func (d noticeRow) words() (outcome, why string) {
	why, known := noticeReasons[d.reason]
	if strings.HasPrefix(d.reason, attention.ReasonInhibitedPrefix) {
		why, known = "a message about the larger problem behind it had just been sent", true
	}
	if !known {
		why = reasonUnknown
	}
	switch disp := proactive.Disposition(d.disposition); {
	case d.shadow || disp == proactive.DispLog:
		return "only recorded", why
	case disp == proactive.DispDrop && d.reason == attention.ReasonMuted:
		return "muted, not sent", why
	case disp == proactive.DispDrop:
		return "dropped, not sent", why
	case disp == proactive.DispDigest && d.delivered:
		return "sent in a digest", why
	case disp == proactive.DispDigest && d.noDigest && !d.ownerAlert:
		return "held back, not sent", why + "; it was held for the daily digest, which is switched off"
	case disp == proactive.DispDigest:
		return "waiting for the next digest", why
	case d.delivered:
		if !known {
			why = "" // it was sent: there is nothing to explain
		}
		return "sent", why
	case d.settled:
		return "not sent", "the chat could not be reached"
	case d.age < sendingFor:
		return "being sent", ""
	}
	return "not confirmed as sent", "the chat may have been out of reach, or the assistant stopped before it was sent"
}

// noticeReasons words the reasons of pkg/attention.
var noticeReasons = map[string]string{
	attention.ReasonOff:              "notices were switched off",
	attention.ReasonShadow:           "its trigger, or all notices, were in trial (shadow) mode, which sends nothing; an alert that also runs as a scheduled task may have been sent by that",
	attention.ReasonMuted:            "the owner had muted it",
	attention.ReasonDedupSame:        "the owner had already been told the same thing a short while before",
	attention.ReasonDedupQueued:      "the same thing was already waiting for the digest",
	attention.ReasonProtective:       "a protective warning is sent at any hour",
	attention.ReasonQuietHours:       "it came in the owner's quiet hours",
	attention.ReasonInfoToDigest:     "it was for information only, and those go into the daily digest",
	attention.ReasonLowAcceptance:    "the owner has seldom found this kind useful at that hour",
	attention.ReasonHoldout:          "one of a few held back at random, to learn whether this kind is useful",
	attention.ReasonBudget:           "the day's limit of messages the assistant sends of its own accord was used up",
	attention.ReasonComposeLLM:       "",
	attention.ReasonTemplate:         "",
	attention.ReasonOwnerAlertQuiet:  "an alert the owner set is sent in quiet hours too",
	attention.ReasonOwnerAlertLimit:  "this alert had already sent as many messages as one alert may in a day",
	attention.ReasonDeferred:         "it could not be sent when it happened",
	attention.ReasonEndedBeforeDigest: "it was over before the digest, and the owner had not been told of it",
}

// noticeKinds words what a trigger id starts with.
var noticeKinds = map[string]string{
	"price_cross":          "price alert",
	"indicator_cross":      "indicator alert",
	"time_at":              "reminder",
	"move_vs_vol":          "unusual price move",
	"drawdown":             "portfolio drawdown",
	"allocation_drift":     "portfolio away from its target",
	"liquidation_distance": "liquidation risk",
	"dn_health":            "delta-neutral plan warning",
	"dn_recover":           "delta-neutral plan recovery",
	"dn":                   "delta-neutral plan warning",
	"data_stale":           "account or price data out of reach",
	"goal_discrepancy":     "a goal is off track",
	"news_relevant":        "news",
	"external":             "message from an outside system",
	"heartbeat":            "the assistant's own periodic check",
	"memory":               "memory suggestion",
	"reflection":           "suggested change",
}

const otherNotice = "other notice"

func noticeKind(triggerID string) string {
	kind, _, _ := strings.Cut(triggerID, ":")
	if w, ok := noticeKinds[kind]; ok {
		return w
	}
	return otherNotice
}
