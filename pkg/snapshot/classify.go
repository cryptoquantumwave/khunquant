package snapshot

import (
	"regexp"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
)

// The error texts of the collector are the exchange packages' own, so the reading
// of them lives here. The order matters: a transport error quotes the request URL,
// with its "apiKey=" and "signature=", so URLs are removed first and codes are
// matched before words. When nothing is certain the class is unknown.

var (
	urlRe = regexp.MustCompile(`(?i)\bhttps?://[^\s"']+`)
	// codeRe finds numbers that stand alone, so that 1.50119 is not the code 50119.
	codeRe = regexp.MustCompile(`(?:^|[^\w.-])(-?[0-9]{4,5})(?:$|[^\w.])`)
	// statusRe is an HTTP status as the clients write it: "HTTP 429", "[503]".
	statusRe = regexp.MustCompile(`(?:http |\[)([45][0-9]{2})\b`)
	// bitkubCodeRe is the numeric "error" of a Bitkub response body.
	bitkubCodeRe = regexp.MustCompile(`"error"\s*:\s*([0-9]+)`)
	missingRe    = regexp.MustCompile(`(api_key|app_code|api_secret|app_secret|passphrase)\b[^;]*\b(is|are) required|decode app_secret`)
)

var venueCodes = map[string]map[string]perception.FailureClass{
	"okx": codes(map[perception.FailureClass][]string{
		// Clock faults, which the client library calls authentication errors.
		perception.FailUnknown:      {"50102", "50112"},
		perception.FailKeyRejected:  {"50101", "50103", "50104", "50105", "50106", "50107", "50110", "50111", "50113", "50114", "50119"},
		perception.FailNotPermitted: {"50030", "50100", "50120"},
		perception.FailRateLimited:  {"50011", "50061"},
		perception.FailUnreachable:  {"50001", "50004", "50013", "50026"},
	}),
	"binance":   binanceCodes,
	"binanceth": binanceCodes,
}

var binanceCodes = codes(map[perception.FailureClass][]string{
	perception.FailUnknown:     {"-1021"},
	perception.FailKeyRejected: {"-1022", "-2008", "-2014", "-2015"},
	perception.FailRateLimited: {"-1003"},
})

// bitkubCodes are those of Bitkub's numeric "error" field.
var bitkubCodes = codes(map[perception.FailureClass][]string{
	perception.FailKeyRejected:  {"2", "3", "5", "6"},
	perception.FailNotPermitted: {"52"},
})

func codes(in map[perception.FailureClass][]string) map[string]perception.FailureClass {
	out := map[string]perception.FailureClass{}
	for class, list := range in {
		for _, c := range list {
			out[c] = class
		}
	}
	return out
}

// phrases are the client library's error types, as written and as the OKX adapter
// rewrites them, and the words of transport errors. First match wins.
var phrases = []struct {
	class perception.FailureClass
	words []string
}{
	{perception.FailUnknown, []string{"[invalidnonce]", "invalid nonce"}},
	{perception.FailKeyRejected, []string{"[authenticationerror]", "authentication error"}},
	{perception.FailRateLimited, []string{
		"[ratelimitexceeded]", "[ddosprotection]", "rate limit exceeded", "d do s protection",
	}},
	{perception.FailNotPermitted, []string{
		"[permissiondenied]", "[accountsuspended]", "[accountnotenabled]", "[restrictedlocation]",
		"permission denied", "account suspended", "account not enabled", "restricted location",
	}},
	{perception.FailUnreachable, []string{
		"[networkerror]", "[requesttimeout]", "[exchangenotavailable]", "[onmaintenance]", "network error",
		"request timeout", "exchange not available", "on maintenance", "deadline exceeded", "timeout", "timed out",
		"no such host", "connection refused", "connection reset", "connection error", "dial tcp", "dial udp",
		"network is unreachable", "no route to host", "server misbehaving", "unexpected eof",
	}},
}

// ClassifyError reads the collector's error text of one account of the provider.
func ClassifyError(provider, msg string) perception.FailureClass {
	m := strings.ToLower(urlRe.ReplaceAllString(msg, " "))
	provider = strings.ToLower(provider)
	switch {
	case strings.Contains(m, exchanges.ErrNeedsReauth.Error()):
		return perception.FailNeedsReauth
	case missingRe.MatchString(m):
		return perception.FailKeyRejected
	// Both are refusals that carry the status of another one.
	case strings.Contains(m, "insufficient permission"), strings.Contains(m, "oa-login-003"):
		return perception.FailNotPermitted
	// Settrade's login service is closed outside trading hours.
	case strings.Contains(m, "set market is closed"):
		return perception.FailMarketClosed
	}
	if table := venueCodes[provider]; table != nil {
		for _, match := range codeRe.FindAllStringSubmatch(m, -1) {
			if class, ok := table[match[1]]; ok {
				return class
			}
		}
	}
	if provider == "bitkub" {
		if match := bitkubCodeRe.FindStringSubmatch(m); match != nil {
			if class, ok := bitkubCodes[match[1]]; ok {
				return class
			}
			// A number not in the table may be a clock fault, whatever the status says.
			return perception.FailUnknown
		}
	}
	if match := statusRe.FindStringSubmatch(m); match != nil {
		switch status := match[1]; {
		case status == "429" || status == "418":
			return perception.FailRateLimited
		case status[0] == '5':
			return perception.FailUnreachable
		case status == "401":
			// A Settrade 401 after login may be an expired token.
			if provider != "settrade" || strings.Contains(m, "login") {
				return perception.FailKeyRejected
			}
		case status == "403":
			return perception.FailNotPermitted
		}
	}
	for _, p := range phrases {
		for _, w := range p.words {
			if strings.Contains(m, w) {
				return p.class
			}
		}
	}
	return perception.FailUnknown
}

// FailureClasses classifies the accounts that could not be read, keyed as
// ErrorsByAccount.
func (r *CollectResult) FailureClasses() map[string]perception.FailureClass {
	if r == nil {
		return nil
	}
	text := map[string]string{}
	for _, m := range []map[string]string{r.ErrorsByAccount, r.WalletErrorsByAccount} {
		for label, msg := range m {
			text[label] += msg + "; "
		}
	}
	out := make(map[string]perception.FailureClass, len(text))
	for label, msg := range text {
		provider, _, _ := strings.Cut(label, "/")
		out[label] = ClassifyError(provider, msg)
	}
	return out
}
