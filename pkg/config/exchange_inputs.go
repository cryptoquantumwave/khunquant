package config

import (
	"crypto/sha256"
	"fmt"
)

// ExchangeClientInputs identifies everything in c that the factories of one exchange read
// to build a client, so a reload can keep a client whose inputs did not change. It is ""
// for a name it does not know: such a client is rebuilt on every reload. A factory that
// starts to read a setting outside the exchange's own section must add it here.
//
// The result is a digest, because the sections hold secrets.
func (c *Config) ExchangeClientInputs(name string) string {
	if c == nil {
		return ""
	}
	var section any
	switch name {
	case "binance":
		section = c.Exchanges.Binance
	case "binanceth":
		section = c.Exchanges.BinanceTH
	case "bitkub":
		section = c.Exchanges.Bitkub
	case "okx":
		section = c.Exchanges.OKX
	case "settrade":
		section = c.Exchanges.Settrade
	case "webull":
		section = []any{c.Exchanges.Webull, c.Agents.Defaults.Workspace}
	default:
		return ""
	}
	// %#v prints the unexported fields of SecureString, so a changed secret changes it.
	sum := sha256.Sum256(fmt.Appendf(nil, "%#v", section))
	return string(sum[:])
}
