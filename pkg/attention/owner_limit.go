package attention

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
)

// The guard against a storm of the owner's own alerts.
//
// An alert the owner set is not held to the daily budget (rule 8), and its cooldown is the
// owner's to choose, down to a minute. An alert set too close to the price would then write
// all day, so one alert sends at most ownerAlertsPerDay messages in a local day (rule 8b).
// The last of them says that it is the last (lastAlertText); the next firing goes to the
// digest and the ones after it are repeats of that item (rule 3b).

// ownerAlertsPerDay is as many messages as an alert with the default cooldown of an hour
// can send in a day, so only an alert set tighter than that ever meets the limit.
const ownerAlertsPerDay = 24

// ownerMark is the SQL of proactive.Candidate.OwnerRequested, 1 or 0, on a decision row. A
// row whose JSON does not parse or was cut to nothing is not the owner's.
const ownerMark = `(CASE WHEN json_valid(candidate_json) THEN COALESCE(json_extract(candidate_json, '$.OwnerRequested'), 0) ELSE 0 END)`

// alertsToday counts the decisions of triggerID since dayStartMs that went out as a
// message or still may. One whose send was given up is a digest item or was released.
func alertsToday(ctx context.Context, tx *sql.Tx, triggerID string, dayStartMs int64) (int, error) {
	if triggerID == "" {
		return 0, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM attention_decisions
		  WHERE at_ms >= ? AND trigger_id = ? AND disposition IN `+sentDispositions+`
		    AND (delivered = 1 OR delivered_at_ms IS NULL)`, dayStartMs, triggerID).Scan(&n); err != nil {
		return 0, fmt.Errorf("attention: count an alert's messages: %w", err)
	}
	return n, nil
}

// limitQueued reports whether the digest already has an item that says triggerID went off
// past its limit since dayStartMs. One says it for the rest of the day: the dedup window can
// be a minute, and every firing of a reminder has a dedup key of its own.
func limitQueued(ctx context.Context, tx *sql.Tx, triggerID string, dayStartMs int64) (bool, error) {
	return exists(ctx, tx,
		`SELECT 1 FROM attention_decisions
		  WHERE at_ms >= ? AND trigger_id = ? AND disposition = 'digest' AND reason = ? AND delivered = 0
		  LIMIT 1`, dayStartMs, triggerID, ReasonOwnerAlertLimit)
}

// lastAlertText tells the owner, in the last message of the day from one alert, that no
// more will come today.
func lastAlertText(thai bool) string {
	n := strconv.Itoa(ownerAlertsPerDay)
	if thai {
		return "วันนี้การแจ้งเตือนนี้ทำงานครบ " + n + " ครั้งแล้ว วันนี้จึงจะไม่ส่งข้อความเรื่องนี้อีก ถ้าเกิดขึ้นอีกจะอยู่ในสรุปประจำวันครับ"
	}
	return "This alert has gone off " + n + " times today, so I won't message you about it again today. If it goes off again, the daily digest will say so."
}
