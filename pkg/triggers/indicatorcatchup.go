package triggers

import (
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// minStaleAfter is the least age at which a closed bar is old news: a bar that closed
// longer ago than this and than two bars moves an alert's state but does not fire it.
const minStaleAfter = time.Hour

// crossing is a firing of an alert in one read.
type crossing struct {
	at    time.Time // when the bar that went over the line closed
	value float64   // the indicator on that bar
	late  bool      // the message has to say when: it was not the newest bar
}

// observe is step for a value too old to tell anyone about: the alert's side and its
// re-arm follow it, but nothing fires and an armed alert stays armed, so that a value
// still over the line fires on the next fresh bar. A first observation on the target
// side of an alert that fires then is left for that bar.
func (l line) observe(st *crossState, v float64, now time.Time) {
	if st.Done {
		return
	}
	target := l.onTarget(v)
	if st.Side == "" && target && l.fireIfAlready {
		return
	}
	first := st.Side == ""
	if target == l.above {
		st.Side = DirAbove
	} else {
		st.Side = DirBelow
	}
	switch {
	case first:
		st.Armed = !target
	case !st.Armed:
		if l.inRetreat(v) {
			st.Retreated = true
		}
		if st.Retreated && l.cooledDown(st, now) {
			st.Armed, st.Retreated = true, false
		}
	}
}

// width is how many closes each bar of c is computed on: as many as a read at its own
// close carried.
func (t *indicatorCross) width(c perception.CandleClose) int {
	return max(t.p.Lookback(), len(c.Closes)-len(c.ClosedAt)+1)
}

// valueAt is the indicator at the bar that ends c.Closes[:end].
func (t *indicatorCross) valueAt(c perception.CandleClose, end int) (float64, bool) {
	if len(c.ClosedAt) == 0 {
		return t.p.IndicatorValue(c.Closes[:end])
	}
	return t.p.IndicatorValue(c.Closes[max(end-t.width(c), 0):end])
}

// judge steps the alert through every bar that is new in c, oldest first, each on the
// closes up to it, and returns its first firing. latest is the value at the newest
// bar. An event that does not say when its bars closed has one new bar.
//
// A firing is dated to the bar on which the value went over the line, which after a
// gap is older than the bar that fired. That bar is known if the value was seen on the
// other side before it; if not, the alert speaks of now, unless the value has since
// gone back.
func (t *indicatorCross) judge(cs *crossState, c perception.CandleClose, latest float64, now time.Time) *crossing {
	n := len(c.ClosedAt)
	if n == 0 {
		if t.line.step(cs, latest, now) {
			return &crossing{at: now, value: latest}
		}
		return nil
	}
	// seenOff: the value was on the other side of the line before the bar in hand;
	// over is the bar on which it last went over.
	seenOff := cs.Side != "" && (cs.Side == DirAbove) != t.line.above
	var over crossing
	staleAfter := max(2*c.BarLength, minStaleAfter)
	var hit *crossing
	for i, closed := range c.ClosedAt {
		end := len(c.Closes) - n + 1 + i
		if end < t.p.minBars() {
			continue
		}
		value, ok := t.valueAt(c, end)
		if !ok {
			continue
		}
		switch {
		case !t.line.onTarget(value):
			seenOff, over = true, crossing{}
		case seenOff && over.at.IsZero():
			over = crossing{at: closed, value: value}
		}
		if now.Sub(closed) > staleAfter {
			t.line.observe(cs, value, closed)
			continue
		}
		// A second crossing in the same read is used up: one message says it all.
		if t.line.step(cs, value, closed) && hit == nil {
			if over.at.IsZero() {
				hit = &crossing{at: closed, value: value, late: !t.line.onTarget(latest)}
			} else {
				first := over
				first.late = i < n-1 || !first.at.Equal(closed)
				hit = &first
			}
		}
	}
	return hit
}

// lateCandidate is the candidate of a crossing on a bar that is not the newest: it
// says when it crossed and what the value is now.
func (t *indicatorCross) lateCandidate(hit *crossing, latest float64, trust proactive.Trust,
	v worldmodel.View,
) proactive.Candidate {
	at := hit.at.In(v.Now().Location())
	if t.cfg.Location != nil {
		if loc := t.cfg.Location(); loc != nil {
			at = hit.at.In(loc)
		}
	}
	c := t.candidateSince(latest, whenText(t.cfg.isThai(), at, v.Now()), trust, v)
	c.Evidence["crossed_value"] = hit.value
	c.Evidence["crossed_at"] = at.Format(time.RFC3339)
	return c
}

// crossLateTitle is crossTitle for a crossing that happened on an earlier bar.
func crossLateTitle(thai bool, subject string, above bool, provider, threshold, now, when string) string {
	where := providerName(provider)
	switch {
	case thai && above:
		return clipTitle(subject + " ขึ้นทะลุระดับ " + threshold + " ที่คุณตั้งไว้บน " + where + " เมื่อ " + when + " ตอนนี้อยู่ที่ " + now + " ครับ")
	case thai:
		return clipTitle(subject + " ลงต่ำกว่าระดับ " + threshold + " ที่คุณตั้งไว้บน " + where + " เมื่อ " + when + " ตอนนี้อยู่ที่ " + now + " ครับ")
	case above:
		return clipTitle(subject + " crossed above your " + threshold + " line on " + where + " at " + when + " — it's at " + now + " now.")
	}
	return clipTitle(subject + " fell below your " + threshold + " line on " + where + " at " + when + " — it's at " + now + " now.")
}
