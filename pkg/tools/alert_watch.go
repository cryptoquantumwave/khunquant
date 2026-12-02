package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// marketWatchProblem says why nothing will read the market data an alert needs, or ""
// when something can. The market source reads a price through the account the alert
// names (the provider's default account when it names none) and only if that account's
// permissions allow market_data: the same check, made here so that the owner is told
// when the alert is created, not left to believe it is armed while no price is ever read.
// It is a pure configuration check: it builds no provider and makes no request.
func marketWatchProblem(cfg *config.Config, provider, account string) string {
	if cfg == nil || provider == "" {
		return ""
	}
	if err := broker.CheckPermission(cfg, provider, account, config.ScopeMarketData); err != nil {
		return err.Error()
	}
	return ""
}

// notWatchedNote is appended to the result of a create whose alert cannot be watched.
func notWatchedNote(problem string) string {
	if problem == "" {
		return ""
	}
	return "\n  WARNING: this alert is NOT being watched: nothing can read the price it needs, so it will not fire. " + problem
}

// specWatchProblem is marketWatchProblem for a stored alert spec: price and indicator
// alerts read market data through the provider and account they name.
func specWatchProblem(cfg *config.Config, s triggers.Spec) string {
	if s.Mode == triggers.ModeOff {
		return "" // done: it is not waiting on anything
	}
	var p struct {
		Provider string `json:"provider"`
		Account  string `json:"account"`
	}
	if (s.Kind != triggers.KindPriceCross && s.Kind != triggers.KindIndicatorCross) || json.Unmarshal(s.Params, &p) != nil {
		return ""
	}
	return marketWatchProblem(cfg, p.Provider, p.Account)
}

// notWatchedSection lists, under a list of alerts, those that cannot be watched.
func notWatchedSection(cfg *config.Config, specs []triggers.Spec) string {
	var sb strings.Builder
	for _, s := range specs {
		if problem := specWatchProblem(cfg, s); problem != "" {
			fmt.Fprintf(&sb, "  %s: %s\n", s.ID, problem)
		}
	}
	if sb.Len() == 0 {
		return ""
	}
	return "\nNOT being watched (nothing can read the price they need, so they will not fire):\n" + sb.String()
}
