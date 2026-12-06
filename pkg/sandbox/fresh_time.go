package sandbox

import (
	"bytes"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A price fixture is a recording: its exchange timestamp is the moment it was
// recorded, which is never "now" for the one who plays it back. The market source
// refuses a price whose exchange timestamp is older than twice its interval (an old
// price must not pass for a current one), so a developer sandbox that played a ticker
// back verbatim could never feed a price alert: every read was dropped as stale.
//
// freshTickerTime therefore stamps the ticker routes' own timestamp fields with the
// wall clock when the developer sandbox's router plays a fixture back. Nothing else
// in a body changes, and the locked lab does not use it: there the Chain answers
// first, from a market book that keeps the lab's own clock, and a fixture it plays
// back stays byte-for-byte what was recorded.
var (
	binanceCloseTimeRE = regexp.MustCompile(`("closeTime"\s*:\s*)\d+`)
	binanceOpenTimeRE  = regexp.MustCompile(`("openTime"\s*:\s*)\d+`)
	okxTickerTsRE      = regexp.MustCompile(`("ts"\s*:\s*)"\d+"`)
)

// freshTickerTime returns body with the ticker timestamps of the venue's ticker routes
// set to now, and body itself for any other route. Only the numbers are replaced.
func freshTickerTime(venue, path string, body []byte, now time.Time) []byte {
	ms := now.UnixMilli()
	switch {
	case venue == "binance" && strings.Contains(path, "/ticker/24hr"):
		out := binanceCloseTimeRE.ReplaceAll(body, []byte("${1}"+strconv.FormatInt(ms, 10)))
		return binanceOpenTimeRE.ReplaceAll(out, []byte("${1}"+strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10)))
	case venue == "okx" && strings.HasPrefix(path, "/api/v5/market/ticker"):
		return okxTickerTsRE.ReplaceAll(body, []byte(`${1}"`+strconv.FormatInt(ms, 10)+`"`))
	}
	return body
}

// freshResponse is resp with its body's ticker timestamps made current, or resp when
// there is nothing to change.
func freshResponse(venue, path string, query url.Values, resp *Response, now time.Time) *Response {
	if resp == nil || len(resp.Body) == 0 {
		return resp
	}
	body := freshTickerTime(venue, path, resp.Body, now)
	body = freshFundingHistory(venue, path, query, body, now)
	if bytes.Equal(body, resp.Body) {
		return resp
	}
	c := *resp
	c.Body = body
	return &c
}
