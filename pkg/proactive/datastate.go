package proactive

import "time"

// DataHealth is what is known of a data source or of one account the portfolio reads.
type DataHealth string

const (
	DataUnknown    DataHealth = ""
	DataOK         DataHealth = "ok"
	DataUnreadable DataHealth = "unreadable"
	DataQuiet      DataHealth = "quiet"  // a source that stopped speaking and reported no error
	DataClosed     DataHealth = "closed" // an account shut with its market: says nothing of a fault
)

// DataState is the health of one source or account as it was last looked at.
type DataState struct {
	Account bool   // Name is an account key ("okx/main") and not a source ("portfolio")
	Name    string // as it stands in a data_stale candidate's key or Evidence
	Health  DataHealth
	// Current says that Health holds now. Without it, it is only what was seen at Seen.
	Current bool
	// Since is when this health began, zero when nobody saw it begin.
	Since time.Time
	Seen  time.Time
}

// DataView is what is known of all of them at one moment.
type DataView struct {
	States []DataState
	// Label is how the owner reads an account key: "main (OKX)". Nil: the key's own words.
	Label func(account string) string
}
