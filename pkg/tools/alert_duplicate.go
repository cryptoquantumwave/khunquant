package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// An alert that is asked for again while it is active is not made twice: a model
// that repeats a create would otherwise leave the owner with several messages.

// alertIdentity is what makes two alerts the same one. The note and the cooldown
// are not part of it.
type alertIdentity struct {
	account   string // provider/account, the default account resolved
	symbol    string
	timeframe string
	indicator string // trigger vocabulary; empty for a price alert
	period    int
	condition string
	threshold float64
	recurring bool
}

// alertTerms is an alert as far as a repeated create looks at it.
type alertTerms struct {
	id       alertIdentity
	note     string
	cooldown int // as stored: 0 is the default
}

// alertIndicator reads an indicator name and period the way an alert is created:
// "rsi", "RSI14" and RSI with no period are all RSI 14.
func alertIndicator(indicator string, period int) (family string, _ int) {
	family = strings.ToUpper(strings.TrimRightFunc(indicator, unicode.IsDigit))
	if period <= 0 {
		digits := strings.TrimLeftFunc(indicator, func(r rune) bool { return !unicode.IsDigit(r) })
		period, _ = strconv.Atoi(digits)
	}
	if period <= 0 {
		switch family {
		case "RSI":
			period = 14
		case "SMA", "EMA":
			period = 20
		}
	}
	return family, period
}

func priceTerms(cfg *config.Config, provider, account, symbol, condition string, threshold float64,
	recurring bool, note string, cooldown int,
) alertTerms {
	return alertTerms{
		id: alertIdentity{
			account:   broker.AccountKey(cfg, provider, account),
			symbol:    strings.ToUpper(strings.TrimSpace(symbol)),
			condition: condition,
			threshold: threshold,
			recurring: recurring,
		},
		note:     triggers.CleanAlertMessage(note),
		cooldown: cooldown,
	}
}

// indicatorTerms takes the indicator in the trigger vocabulary ("rsi", "macd_line").
func indicatorTerms(cfg *config.Config, provider, account, symbol, timeframe, indicator string, period int,
	condition string, threshold float64, recurring bool, note string, cooldown int,
) alertTerms {
	t := priceTerms(cfg, provider, account, symbol, condition, threshold, recurring, note, cooldown)
	if timeframe == "" {
		timeframe = "1h"
	}
	t.id.timeframe, t.id.indicator, t.id.period = timeframe, indicator, period
	return t
}

// cronIndicatorTerms reads a cron payload's indicator, older spellings included.
func cronIndicatorTerms(cfg *config.Config, p IndicatorAlertPayload) alertTerms {
	family, period := alertIndicator(p.Indicator, p.Period)
	kind := strings.ToLower(family)
	if family == "MACD" {
		kind, period = triggers.IndMACDLine, 0
	}
	return indicatorTerms(cfg, p.ProviderID, p.Account, p.Symbol, p.Timeframe, kind, period,
		p.Condition, p.Threshold, p.Recurring, p.AlertMsg, p.CooldownMinutes)
}

// specTerms reads a registry alert that would still tell the owner: a live one. A
// fired one is off, and one in shadow says nothing.
func specTerms(cfg *config.Config, s triggers.Spec) (alertTerms, bool) {
	if !isAlertOrigin(s.Origin) || s.Mode != triggers.ModeLive {
		return alertTerms{}, false
	}
	switch s.Kind {
	case triggers.KindPriceCross:
		var p triggers.PriceCrossParams
		if json.Unmarshal(s.Params, &p) == nil {
			return priceTerms(cfg, p.Provider, p.Account, p.Symbol, p.Direction, p.Threshold,
				p.Recurring, p.Message, p.CooldownMin), true
		}
	case triggers.KindIndicatorCross:
		var p triggers.IndicatorCrossParams
		if json.Unmarshal(s.Params, &p) == nil {
			return indicatorTerms(cfg, p.Provider, p.Account, p.Symbol, p.Timeframe, p.Indicator, p.Period,
				p.Direction, p.Threshold, p.Recurring, p.Message, p.CooldownMin), true
		}
	}
	return alertTerms{}, false
}

// sameSpec is the test a registry create makes under its own lock.
func sameSpec(cfg *config.Config, want alertTerms) func(triggers.Spec) bool {
	return func(s triggers.Spec) bool {
		have, ok := specTerms(cfg, s)
		return ok && have.id == want.id
	}
}

// cronAlertMu makes the look for an active alert and the add of a new one a single
// step, for both alert tools.
var cronAlertMu sync.Mutex

// findCronAlert returns the enabled alert job that is the wanted alert for the same
// chat. A fired one-shot is removed, so it does not count.
func findCronAlert(cfg *config.Config, cs *cron.CronService, want alertTerms, channel, chatID string,
) (string, alertTerms, bool) {
	for _, j := range cs.ListJobs(false) {
		if j.Payload.Channel != channel || j.Payload.To != chatID {
			continue
		}
		var have alertTerms
		switch {
		case strings.HasPrefix(j.Name, JobPrefixPriceAlert):
			var p PriceAlertPayload
			if json.Unmarshal([]byte(j.Payload.Message), &p) != nil {
				continue
			}
			have = priceTerms(cfg, p.ProviderID, p.Account, p.Symbol, p.Condition, p.Threshold,
				p.Recurring, p.AlertMsg, p.CooldownMinutes)
		case strings.HasPrefix(j.Name, JobPrefixIndicatorAlert):
			var p IndicatorAlertPayload
			if json.Unmarshal([]byte(j.Payload.Message), &p) != nil {
				continue
			}
			have = cronIndicatorTerms(cfg, p)
		default:
			continue
		}
		if have.id == want.id {
			return j.ID, have, true
		}
	}
	return "", alertTerms{}, false
}

// alreadyActive answers a repeated create. It is a success, and it says so when the
// note or cooldown asked for now differs from the stored one.
func alreadyActive(kind, id, what string, have, want alertTerms) string {
	out := fmt.Sprintf("%s already active (ID: %s), so no new one was created.\n  %s", kind, id, what)
	cooldown := EffectiveAlertCooldownMinutes(have.cooldown)
	noteDiffers := have.note != want.note
	cooldownDiffers := want.id.recurring && cooldown != EffectiveAlertCooldownMinutes(want.cooldown)
	if !noteDiffers && !cooldownDiffers {
		return out
	}
	kept := "its own note"
	if want.id.recurring {
		kept += fmt.Sprintf(" and cooldown (%d minutes)", cooldown)
	}
	return out + fmt.Sprintf("\n  It keeps %s; what was asked for now was NOT applied. "+
		"To change it, cancel alert %s and create it again.", kept, id)
}
