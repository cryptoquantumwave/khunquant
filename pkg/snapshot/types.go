package snapshot

import (
	"slices"
	"time"
)

// Position represents a single asset holding within a snapshot.
// It is market-agnostic: Source can be an exchange, broker, or any other provider.
type Position struct {
	ID         int64
	SnapshotID int64
	Source     string // "binance", "tdameritrade", "interactive-brokers"
	Account    string // "HighRiskPort", "Roth-IRA", ""
	Category   string // "spot", "futures_usdt", "stock", "forex", "bond"
	Asset      string // "BTC", "AAPL", "EUR/USD"
	Quantity   float64
	Quote      string            // quote currency for Price and Value (e.g. "USDT", "THB")
	Price      float64           // unit price in Quote currency
	Value      float64           // quantity * price
	Meta       map[string]string // "locked", "unrealized_pnl", "sector", etc.
}

// Snapshot captures the state of a portfolio at a point in time.
type Snapshot struct {
	ID         int64
	TakenAt    time.Time
	Quote      string // "USDT", "USD", "THB", "EUR"
	TotalValue float64
	Label      string // "daily", "heartbeat", "pre-rebalance"
	Note       string
	Positions  []Position
}

// MetaPriceSource is the Position.Meta key that says where Price and Value came from when
// that is not a quote. It is absent from a position priced with a quote, and from an
// unpriced one.
const MetaPriceSource = "price_source"

// The values of MetaPriceSource: both are the broker's own position data.
const (
	PriceSourceMarketValue = "broker_market_value"
	PriceSourceLastPrice   = "broker_last_price"
)

// BrokerPriced lists, sorted and without duplicates, the holdings valued from the broker's
// position data and not from a quote, as "exchange/account:ASSET".
func (s *Snapshot) BrokerPriced() []string {
	var out []string
	for _, p := range s.Positions {
		if p.Meta[MetaPriceSource] != "" {
			out = append(out, accountLabel(p.Source, p.Account)+":"+p.Asset)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// QueryFilter controls which snapshots are returned by QuerySnapshots.
type QueryFilter struct {
	Since, Until         *time.Time
	Label, Source, Asset string
	Limit, Offset        int // default limit=20, max=100
}

// SummaryFilter controls which snapshots are included in SnapshotSummary.
type SummaryFilter struct {
	Since, Until  *time.Time
	Label, Source string
	GroupBy       string // "day", "week", "month", "source"
}

// DeleteFilter controls which snapshots are removed by DeleteSnapshots.
type DeleteFilter struct {
	ID       *int64
	Before   *time.Time
	Label    string
	KeepLast int // safety: always keep N most recent (default 5)
}

// Summary is the result of SnapshotSummary.
type Summary struct {
	Count         int
	Earliest      time.Time
	Latest        time.Time
	MinValue      float64
	MaxValue      float64
	AvgValue      float64
	LatestValue   float64
	Change        float64 // latest - earliest (change from start)
	ChangePct     float64
	PrevValue     float64 // second-to-last snapshot value
	PrevChange    float64 // latest - previous (change from immediate previous)
	PrevChangePct float64
	Quote         string
	Groups        []GroupSummary

	// The fields below are filled for automatic snapshots, which may leave out
	// accounts that could not be read (MissingFromNote). Partial counts those, and
	// Missing names every account any of them leaves out. MixedCoverage says the
	// snapshots do not all cover the same accounts; ChangeMixed and PrevMixed say
	// it of the two ends of Change and PrevChange, which then measure no gain or
	// loss.
	Partial       int
	Missing       []string
	MixedCoverage bool
	ChangeMixed   bool
	PrevMixed     bool
}

// GroupSummary is a single group in a Summary result.
type GroupSummary struct {
	Key                          string
	Count                        int
	AvgValue, MinValue, MaxValue float64
}

const (
	// LabelAuto labels the snapshots the scheduled portfolio source takes. The label
	// is reserved: SaveSnapshot refuses it, so a snapshot that the owner or the model
	// took can never be pruned by PruneAuto.
	LabelAuto = "auto"

	// AutoNote is the note every automatic snapshot carries (AutoNoteWith adds the
	// list of unpriced assets after it). PruneAuto and every listing require an
	// automatic note as well as the label, so a snapshot saved with the label "auto" before the
	// label was reserved is left alone.
	AutoNote = "scheduled portfolio snapshot (perception)"
)
