package tools

import (
	"fmt"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// slowPricePoll is the longest market poll interval that is not worth a word: above
// it, a price alert is noticeably later than the owner would expect.
const slowPricePoll = 5 * time.Minute

// pricePollNote says how often a price alert is really checked, when that is rarely.
// Indicator alerts are read when their bar closes and need no such note.
func pricePollNote(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	poll := time.Duration(cfg.Proactive.Perception.MarketPollSeconds) * time.Second
	if poll <= slowPricePoll {
		return ""
	}
	every := ""
	switch {
	case poll == time.Hour:
		every = "1 hour"
	case poll%time.Hour == 0:
		every = fmt.Sprintf("%d hours", poll/time.Hour)
	case poll%time.Minute == 0:
		every = fmt.Sprintf("%d minutes", poll/time.Minute)
	default:
		every = fmt.Sprintf("%d seconds", poll/time.Second)
	}
	return "\n  Price alerts are checked every " + every + " (proactive.perception.market_poll_seconds): " +
		"one can arrive that late, and a move that reverses between two checks is missed."
}

// pricePollSection is pricePollNote under a list of alerts that has a price alert
// being checked.
func pricePollSection(cfg *config.Config, specs []triggers.Spec, live bool) string {
	for _, s := range specs {
		if s.Kind == triggers.KindPriceCross && live && s.Mode == triggers.ModeLive {
			if note := pricePollNote(cfg); note != "" {
				return note + "\n"
			}
			break
		}
	}
	return ""
}
