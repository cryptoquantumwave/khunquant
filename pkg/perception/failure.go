package perception

// FailureClass is why an account could not be read. It is a closed set, so that a
// notice can name the reason and the fix in words of its own: the exchange's text
// stays in the log.
type FailureClass string

const (
	FailKeyRejected  FailureClass = "key_rejected"  // key missing, wrong, expired or refused for this address
	FailNeedsReauth  FailureClass = "needs_reauth"  // a session or 2FA has to be renewed
	FailNotPermitted FailureClass = "not_permitted" // the venue refuses this user or permission
	FailRateLimited  FailureClass = "rate_limited"
	FailUnreachable  FailureClass = "unreachable" // timeout, DNS, connection, 5xx
	// FailMarketClosed is a venue that only lets the account be read while its
	// market is open. Nothing is wrong and there is nothing to do.
	FailMarketClosed FailureClass = "market_closed"
	FailUnknown      FailureClass = "unknown"
)

// Known reports whether c is one of the classes above.
func (c FailureClass) Known() bool {
	switch c {
	case FailKeyRejected, FailNeedsReauth, FailNotPermitted, FailRateLimited, FailUnreachable, FailMarketClosed, FailUnknown:
		return true
	}
	return false
}
