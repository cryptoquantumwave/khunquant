package sandbox

import (
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

// A funding-rate history fixture is a recording too: its newest settlement is the day it
// was recorded. A reader that asks "what did this pay over the last 90 / 180 days" counts
// back from the wall clock, so a recording played back verbatim would age out of every
// window a little more each day (the delta-neutral scan's 3-month and 6-month averages
// need history that reaches back that far).
//
// freshFundingHistory therefore moves a history body forward by a whole number of
// settlement periods, so that its newest row is the last settlement at or before now. Rates,
// spacing and row count are untouched: it is the same recording, shifted in time.
//
// OKX pages its history (100 rows, `after` = rows older than that time); a fixture holds the
// whole recording, so the OKX route is also paged here, which keeps an adapter that walks the
// pages from reading the same rows twice. Binance is cut to what its endpoint serves
// (startTime, endTime, limit, and 500 rows a page without a startTime; see
// pageBinanceFundingHistory). Rows shift, then page. The locked lab
// does not use any of this: its Chain answers funding history from the market book.

const fundingPeriod = 8 * time.Hour

var (
	binanceFundingTimeRE = regexp.MustCompile(`("fundingTime"\s*:\s*)(\d+)`)
	okxFundingTimeRE     = regexp.MustCompile(`("fundingTime"\s*:\s*")(\d+)(")`)
)

// freshFundingHistory returns body with the funding-history route's settlement times moved
// to end at now, and body itself for any other route or a body it cannot read.
func freshFundingHistory(venue, path string, query url.Values, body []byte, now time.Time) []byte {
	switch {
	case venue == "binance" && path == "/fapi/v1/fundingRate":
		return pageBinanceFundingHistory(shiftFundingTimes(binanceFundingTimeRE, body, now), query)
	case venue == "okx" && path == "/api/v5/public/funding-rate-history":
		shifted := shiftFundingTimes(okxFundingTimeRE, body, now)
		return pageOKXFundingHistory(shifted, query)
	}
	return body
}

// shiftFundingTimes adds k settlement periods to every fundingTime in body, k being the
// largest whole number that keeps the newest row at or before now.
func shiftFundingTimes(re *regexp.Regexp, body []byte, now time.Time) []byte {
	var newest int64
	for _, m := range re.FindAllSubmatch(body, -1) {
		if v, err := strconv.ParseInt(string(m[2]), 10, 64); err == nil && v > newest {
			newest = v
		}
	}
	if newest == 0 {
		return body
	}
	k := (now.UnixMilli() - newest) / fundingPeriod.Milliseconds()
	if k <= 0 {
		return body // recorded in the future of this clock: leave it
	}
	shift := k * fundingPeriod.Milliseconds()
	return re.ReplaceAllFunc(body, func(m []byte) []byte {
		sub := re.FindSubmatch(m)
		v, err := strconv.ParseInt(string(sub[2]), 10, 64)
		if err != nil {
			return m
		}
		out := append([]byte{}, sub[1]...)
		out = strconv.AppendInt(out, v+shift, 10)
		if len(sub) > 3 {
			out = append(out, sub[3]...)
		}
		return out
	})
}

// pageOKXFundingHistory applies OKX's `after` (rows older than that time) and `limit`
// (default and maximum 100) to a newest-first {"code","msg","data":[...]} body.
func pageOKXFundingHistory(body []byte, query url.Values) []byte {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(body, &env); err != nil {
		return body
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(env["data"], &rows); err != nil {
		return body
	}
	limit := 100
	if n, err := strconv.Atoi(query.Get("limit")); err == nil && n > 0 && n < limit {
		limit = n
	}
	after, _ := strconv.ParseInt(query.Get("after"), 10, 64)
	out := make([]json.RawMessage, 0, limit)
	for _, r := range rows {
		var row struct {
			FundingTime string `json:"fundingTime"`
		}
		if json.Unmarshal(r, &row) != nil {
			return body
		}
		ts, err := strconv.ParseInt(row.FundingTime, 10, 64)
		if err != nil {
			return body
		}
		if after > 0 && ts >= after {
			continue
		}
		if out = append(out, r); len(out) >= limit {
			break
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return body
	}
	env["data"] = data
	paged, err := json.Marshal(env)
	if err != nil {
		return body
	}
	return paged
}

// Binance's /fapi/v1/fundingRate answers oldest first, 100 rows by default, at most 1000 with
// a startTime and at most 500 without one, whatever limit says (measured against the public
// endpoint). Without a startTime the rows are the latest up to endTime; with one, the first
// from it. A fixture holds the whole recording, so the route is cut to that here: a reader that
// asks for more than 500 rows with no startTime gets one page of 500, as it does against the
// real exchange, and must page to get the rest.
const (
	binanceFundingDefaultLimit = 100
	binanceFundingMaxLimit     = 1000
	binanceFundingNoStartLimit = 500
)

// pageBinanceFundingHistory applies startTime and endTime (both inclusive) and limit to an
// oldest-first array body, and returns body itself when it cannot read it.
func pageBinanceFundingHistory(body []byte, query url.Values) []byte {
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return body
	}
	limit := binanceFundingDefaultLimit
	if n, err := strconv.Atoi(query.Get("limit")); err == nil && n > 0 {
		limit = min(n, binanceFundingMaxLimit)
	}
	start, startErr := strconv.ParseInt(query.Get("startTime"), 10, 64)
	hasStart := startErr == nil
	end, endErr := strconv.ParseInt(query.Get("endTime"), 10, 64)
	if endErr != nil || end <= 0 {
		end = math.MaxInt64
	}
	if !hasStart {
		limit = min(limit, binanceFundingNoStartLimit)
	}
	kept := []json.RawMessage{}
	for _, r := range rows {
		var row struct {
			FundingTime int64 `json:"fundingTime"`
		}
		if json.Unmarshal(r, &row) != nil {
			return body
		}
		if row.FundingTime > end || (hasStart && row.FundingTime < start) {
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) == len(rows) && len(kept) <= limit {
		return body // nothing cut: the recording as it is
	}
	if len(kept) > limit {
		if hasStart {
			kept = kept[:limit]
		} else {
			kept = kept[len(kept)-limit:]
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return body
	}
	return out
}
