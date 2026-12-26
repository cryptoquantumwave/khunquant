package triggers

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

const (
	drawdownWindow = 24 * time.Hour
	// peakHysteresisPP: a drawdown from the peak has to recover this many points under
	// a tier's line before the tier counts as left (so that re-entering it is news).
	peakHysteresisPP = 1.0
	// baselineMaxAge: the day-start baseline of a day older than this is not used (the
	// model starts a new one at the first snapshot of every owner-local day).
	baselineMaxAge = 36 * time.Hour
	// classSumTolerance: ByClass has to add up to the total within this fraction.
	classSumTolerance = 0.005

	drawRefDay  = "day"
	drawRefPeak = "peak"
)

type drawState struct {
	// Day is the owner-local date the "day" ledger belongs to; a new date forgets it.
	Day string                 `json:"d,omitempty"`
	L   map[string]ledgerEntry `json:"l,omitempty"`
	RB  rebaseCount            `json:"rb"`
}

// rebaseCount counts, for one owner-local day, how many times the model moved the
// day-start baseline because the set of unpriced assets changed. The count lives here
// and not in the world model.
type rebaseCount struct {
	Date  string `json:"date,omitempty"`
	Start int64  `json:"start,omitempty"` // DayStartAt, unix ms
	N     int    `json:"n,omitempty"`
	// Missing is the set of accounts left out at the last look, and Accounts how
	// many of the N re-bases came with a change of it.
	Missing  string `json:"missing,omitempty"`
	Accounts int    `json:"accounts,omitempty"`
	// Closed are those of Missing that were out because their market was closed.
	Closed   string `json:"closed,omitempty"`
	Notified bool   `json:"notified,omitempty"`
}

type drawdown struct {
	id  string
	p   DrawdownParams
	cfg PortfolioConfig
}

func drawdownFactory(cfg PortfolioConfig) Factory {
	return func(spec Spec) (Trigger, error) {
		p, err := decodeParams(spec.Params, DefaultDrawdownParams())
		if err != nil {
			return nil, err
		}
		return &drawdown{id: spec.Kind + ":" + spec.ID, p: p, cfg: cfg}, nil
	}
}

func (t *drawdown) ID() string { return t.id }

func (t *drawdown) Kinds() []events.Kind {
	return []events.Kind{events.KindPerceptionPortfolioSnapshot}
}

func (t *drawdown) Demands() []perception.Demand { return nil }

// tierOf is how many of the ascending tiers a drawdown of dd percent has reached.
func tierOf(dd float64, tiers []float64) int {
	n := 0
	for _, x := range tiers {
		if dd >= x {
			n++
		}
	}
	return n
}

// Evaluate judges the portfolio snapshot THIS event brought against the day-start
// baseline and the 30-day peak, both of which the world model keeps on the same
// footing as the total (see worldmodel.PortfolioView). It never subtracts one view
// from another: the model re-bases both when the set of unpriced assets changes and
// refuses to make a change across a re-base, so the figures read here are always
// comparable.
//
// It refuses, and counts, a snapshot that is stale, restored, from a source below the
// exchange's trust, whose class values do not add up to its total, or while the
// portfolio source reports it cannot read an account that the snapshot does not
// name as left out (a half-loaded portfolio must never look like a drawdown).
// Tiers escalate only: inside the 24-hour window a tier is said only if it is higher
// than the last one said for that reference, and the ledger is forgotten after the
// window.
//
// A drawdown is at most a Warning. Nothing here is protective and nothing acts.
func (t *drawdown) Evaluate(_ context.Context, v worldmodel.View, d worldmodel.Diff, st *State) ([]proactive.Candidate, error) {
	pf, ok := t.cfg.snapshotOf(v, d)
	if !ok {
		return nil, nil
	}
	stats := t.cfg.stats()
	now := v.Now()
	var s drawState
	if len(st.Raw) > 0 && json.Unmarshal(st.Raw, &s) != nil {
		s = drawState{}
	}
	if s.L == nil {
		s.L = map[string]ledgerEntry{}
	}
	prevRaw := string(st.Raw)
	var out []proactive.Candidate

	// Re-base counting: the day-start baseline moved inside the same local day.
	startMS := pf.DayStartAt.UnixMilli()
	missing := strings.Join(pf.Missing, ",")
	closed := closedAccounts(pf)
	if pf.DayDate != "" {
		if s.RB.Date != pf.DayDate {
			s.RB = rebaseCount{Date: pf.DayDate, Start: startMS}
		} else if s.RB.Start != startMS {
			// A market closing for lunch or the night, and opening again, is not the
			// unsteadiness the notice is about.
			if !onlyClosedChanged(s.RB, pf) {
				s.RB.N++
				if s.RB.Missing != missing {
					s.RB.Accounts++
				}
			}
			s.RB.Start = startMS
			stats.DrawdownRebased.Add(1)
		}
		s.RB.Missing, s.RB.Closed = missing, closed
		if s.RB.N >= t.p.RebaseNoticeCount && !s.RB.Notified {
			s.RB.Notified = true
			out = append(out, t.rebaseNotice(pf, s.RB.N, s.RB.Accounts, now))
			stats.RebaseNotices.Add(1)
		}
	}

	if ss, ok := v.SourceState(worldmodel.PortfolioSource); ok && ss.Degraded && !ss.Partial {
		stats.DrawdownSourceDegraded.Add(1)
		t.save(st, s, prevRaw)
		return out, nil
	}
	var sum float64
	for _, x := range pf.ByClass {
		sum += x
	}
	if !finite(sum) || math.Abs(sum-pf.TotalUSD) > classSumTolerance*pf.TotalUSD+0.01 {
		stats.DrawdownInconsistent.Add(1)
		t.save(st, s, prevRaw)
		return out, nil
	}

	if s.Day != pf.DayDate {
		delete(s.L, drawRefDay) // a new day, a new baseline, a new ledger
		s.Day = pf.DayDate
	}
	if e, ok := s.L[drawRefDay]; ok && now.Sub(time.UnixMilli(e.AtMS)) >= drawdownWindow {
		delete(s.L, drawRefDay)
	}
	peakWindow := time.Duration(t.p.PeakRepeatDays) * 24 * time.Hour
	if e, ok := s.L[drawRefPeak]; ok && now.Sub(time.UnixMilli(e.AtMS)) >= peakWindow {
		delete(s.L, drawRefPeak)
	}

	baselineOK := pf.DayDate != "" && finite(pf.DayStartUSD) && pf.DayStartUSD > 0 &&
		pf.DayStartAt.Before(pf.At) && v.Fresh(pf.DayStartAt, baselineMaxAge)
	if baselineOK {
		dd := (pf.DayStartUSD - pf.TotalUSD) / pf.DayStartUSD * 100
		if c, ok := t.tier(s.L, drawRefDay, dd, t.p.DayTiers, drawdownWindow, pf.DayStartUSD, pf, d, now); ok {
			out = append(out, c)
		}
	} else {
		stats.DrawdownNoBaseline.Add(1)
	}
	if finite(pf.Peak30dUSD) && pf.Peak30dUSD > 0 && pf.Peak30dUSD >= pf.TotalUSD {
		dd := (pf.Peak30dUSD - pf.TotalUSD) / pf.Peak30dUSD * 100
		// Stepping back under the tier (with a margin) forgets it, so that re-entering
		// counts as entering; a drawdown that merely persists is not news every day.
		if e, ok := s.L[drawRefPeak]; ok {
			if held := tierOf(dd+peakHysteresisPP, t.p.PeakTiers); held < e.Tier {
				if held == 0 {
					delete(s.L, drawRefPeak)
				} else {
					e.Tier = held
					s.L[drawRefPeak] = e
				}
			}
		}
		if c, ok := t.tier(s.L, drawRefPeak, dd, t.p.PeakTiers, peakWindow, pf.Peak30dUSD, pf, d, now); ok {
			out = append(out, c)
		}
	}
	t.save(st, s, prevRaw)
	return out, nil
}

func (t *drawdown) save(st *State, s drawState, prevRaw string) {
	if len(s.L) == 0 {
		s.L = nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return
	}
	if string(raw) != prevRaw {
		st.Raw, st.Dirty = raw, true
	}
}

// tier moves the ledger of ref and returns the candidate when the drawdown reached a
// tier that is worth saying.
func (t *drawdown) tier(led map[string]ledgerEntry, ref string, dd float64, tiers []float64, window time.Duration, baseline float64,
	pf worldmodel.PortfolioView, d worldmodel.Diff, now time.Time) (proactive.Candidate, bool) {
	n := tierOf(dd, tiers)
	if !finite(dd) || n == 0 || !led[ref].escalates(n, now, window) {
		return proactive.Candidate{}, false
	}
	led[ref] = ledgerEntry{Tier: n, AtMS: now.UnixMilli()}
	t.cfg.stats().DrawdownFired.Add(1)
	return t.candidate(ref, n, dd, tiers[n-1], window, baseline, pf, MinInputTrust(d, pf.Trust), now), true
}

func (t *drawdown) candidate(ref string, tier int, dd, line float64, window time.Duration, baseline float64, pf worldmodel.PortfolioView,
	trust proactive.Trust, now time.Time) proactive.Candidate {
	thai := t.cfg.isThai()
	sev := proactive.SeverityWarning
	if ref == drawRefDay && tier == 1 {
		sev = proactive.SeverityNotice
	}
	compose := proactive.ComposeTemplate
	if tier >= 2 {
		compose = proactive.ComposeLLM
	}
	// The tier chooses a word, never a number.
	sharp := tier >= 2
	since := map[bool]map[string]string{
		false: {drawRefDay: "since the start of the day", drawRefPeak: "from its 30-day high"},
		true:  {drawRefDay: "จากต้นวัน", drawRefPeak: "จากจุดสูงสุดใน 30 วันที่ผ่านมา"},
	}[thai][ref]
	amounts := say(thai, "from "+fmtMoney(baseline)+" to "+moneyUSD(pf.TotalUSD), "จาก "+fmtMoney(baseline)+" เหลือ "+moneyUSD(pf.TotalUSD))
	var title string
	switch {
	case thai && sharp:
		title = "พอร์ตของคุณลดลงแรง " + pctText(dd) + " " + since + "ครับ " + amounts
	case thai:
		title = "พอร์ตของคุณลดลง " + pctText(dd) + " " + since + "ครับ " + amounts
	case sharp:
		title = "Your portfolio has dropped sharply: it's down " + pctText(dd) + " " + since + ", " + amounts + "."
	default:
		title = "Your portfolio is down " + pctText(dd) + " " + since + ", " + amounts + "."
	}
	detail := ""
	if pf.UnpricedCount > 0 {
		n := assetsText(thai, pf.UnpricedCount)
		if thai {
			detail = "ตัวเลขนี้ไม่รวม " + n + "ที่ตีราคาไม่ได้ครับ"
		} else {
			detail = "That leaves out " + n + " that can't be priced."
		}
	}
	if len(pf.Missing) > 0 {
		detail = strings.TrimPrefix(detail+"\n"+leftOutText(thai, len(pf.Missing)), "\n")
	}
	return proactive.Candidate{
		DedupKey: DrawdownKey(ref, tier),
		Severity: sev, Salience: clamp01(0.4 + 0.15*float64(tier)), Subject: "portfolio",
		Title: title, Detail: detail,
		Facts: factsLine(say(thai, "Portfolio", "พอร์ต"), signedPct(-dd)+" "+since, fmtMoney(baseline)+" → "+moneyUSD(pf.TotalUSD)),
		Evidence: map[string]any{
			"reference": ref, "tier": tier, "drawdown_pct": dd, "line_pct": line, "total_usd": pf.TotalUSD,
			"baseline_usd": baseline, "unpriced_count": pf.UnpricedCount, "day_date": pf.DayDate,
			"baseline_rebased": pf.DayStartRebased,
		},
		Trust: trust, Compose: compose, DedupWindow: window, At: now,
	}
}

// closedAccounts is the missing accounts of pf that are shut with their market,
// joined as rebaseCount keeps them.
func closedAccounts(pf worldmodel.PortfolioView) string {
	var out []string
	for _, a := range pf.Missing {
		if pf.MissingClasses[a] == perception.FailMarketClosed {
			out = append(out, a)
		}
	}
	return strings.Join(out, ",")
}

// onlyClosedChanged reports whether the accounts left out changed since last, and
// every account that left or returned did so because its market closed.
func onlyClosedChanged(last rebaseCount, pf worldmodel.PortfolioView) bool {
	list := func(s string) []string { return strings.FieldsFunc(s, func(r rune) bool { return r == ',' }) }
	before, wasClosed := list(last.Missing), list(last.Closed)
	changed := false
	for _, a := range pf.Missing {
		if !slices.Contains(before, a) {
			if pf.MissingClasses[a] != perception.FailMarketClosed {
				return false
			}
			changed = true
		}
	}
	for _, a := range before {
		if !slices.Contains(pf.Missing, a) {
			if !slices.Contains(wasClosed, a) {
				return false
			}
			changed = true
		}
	}
	return changed
}

// rebaseNotice is the once-a-day message that the portfolio change alerts cannot be
// relied on: what the total covers keeps changing (accounts that drop out and come
// back, assets that cannot be priced), so the baselines keep moving and a drawdown
// or a move of the total cannot be judged. accounts is how many of the n re-bases
// came with a change in the accounts read.
func (t *drawdown) rebaseNotice(pf worldmodel.PortfolioView, n, accounts int, now time.Time) proactive.Candidate {
	thai := t.cfg.isThai()
	var title string
	switch {
	case accounts > 0 && accounts < n && thai:
		title = "วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะทั้งบัญชีที่อ่านได้และสินทรัพย์ที่ตีราคาได้เปลี่ยนไปมา"
	case accounts > 0 && accounts < n:
		title = "I can't judge portfolio changes reliably today: " +
			"which accounts I can read and which assets can be priced keep changing."
	case accounts > 0 && thai:
		title = "วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะบัญชีที่อ่านได้เปลี่ยนไปมา"
	case accounts > 0:
		title = "I can't judge portfolio changes reliably today: which accounts I can read keeps changing."
	case pf.UnpricedCount > 0 && thai:
		title = "วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะ " + assetsText(true, pf.UnpricedCount) + "ตีราคาได้ไม่สม่ำเสมอ"
	case pf.UnpricedCount > 0:
		title = "I can't judge portfolio changes reliably today: " + assetsText(false, pf.UnpricedCount) + " can't be priced consistently."
	case thai:
		title = "วันนี้ผมยังตัดสินการเปลี่ยนแปลงของพอร์ตได้ไม่แน่นอนครับ เพราะชุดสินทรัพย์ที่ตีราคาไม่ได้เปลี่ยนไปมา"
	default:
		title = "I can't judge portfolio changes reliably today: the set of assets that can't be priced keeps changing."
	}
	detail := "The valuation baseline was reset " + strconv.Itoa(n) + " times today, and drawdown alerts need a steady baseline."
	if thai {
		detail = "จุดเปรียบเทียบมูลค่าถูกตั้งใหม่ " + strconv.Itoa(n) + " ครั้งวันนี้ และการแจ้งเตือนการลดลงของพอร์ตต้องใช้จุดเปรียบเทียบที่คงที่ครับ"
	}
	if accounts > 0 && len(pf.Missing) > 0 {
		names := accountNames(thai, pf.Missing, maxAccountLines)
		detail += "\n" + say(thai, "Left out right now: "+names+".", "ตอนนี้ยังไม่รวม: "+names+" ครับ")
	}
	return proactive.Candidate{
		DedupKey: DrawdownRebaseKey(pf.DayDate),
		Severity: proactive.SeverityNotice, Salience: 0.5, Subject: "portfolio",
		Title: title, Detail: detail,
		Facts:    factsLine(say(thai, "Portfolio", "พอร์ต"), say(thai, "change alerts are unreliable today", "การแจ้งเตือนการเปลี่ยนแปลงยังไม่แน่นอนวันนี้")),
		Evidence: map[string]any{"rebases": n, "account_rebases": accounts, "unpriced_count": pf.UnpricedCount, "day_date": pf.DayDate, "unpriced_truncated": pf.UnpricedTruncated},
		Trust:    proactive.TrustSystem, Compose: proactive.ComposeTemplate, DedupWindow: drawdownWindow, At: now,
	}
}
