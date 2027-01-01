package gatewaylog

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// maxLineBytes bounds one line in the file; it is applied after redaction.
const maxLineBytes = 16 << 10

const hidden = "***REDACTED***"

var (
	ansiRe = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|.)`)

	// The full tool result, base64. Too big to keep and not readable anyway.
	resultRe = regexp.MustCompile(`\s*"?result_b64"?\s*[=:]\s*(?:"[^"]*"?|[A-Za-z0-9+/=_-]*)`)

	// For credentials the launcher has not registered with the logger: OAuth
	// tokens, tokens made after its last config load, a key pasted into a chat.
	// A rule runs only on a line holding one of its hints (lower case), which
	// spares a small computer most of the matching.
	secretRules = []struct {
		hints []string
		re    *regexp.Regexp
		with  string
	}{
		{ // Telegram bot token
			[]string{":"},
			regexp.MustCompile(`\d{6,12}:[A-Za-z0-9_-]{30,}`), hidden,
		},
		{
			[]string{"bearer", "basic"},
			regexp.MustCompile(`(?i)\b(bearer\s+|authorization:\s*basic\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}" + hidden,
		},
		{ // keys that name their issuer
			[]string{"sk-", "xox", "gh", "ya29.", "rt_"},
			regexp.MustCompile(`\b(?:sk-|xox[abposr]-|gh[pousr]_|ya29\.|rt_)[A-Za-z0-9_.-]{16,}`), hidden,
		},
		{ // Google refresh token
			[]string{"1//"},
			regexp.MustCompile(`\b1//[A-Za-z0-9_-]{20,}`), hidden,
		},
		{ // JWT
			[]string{"eyj"},
			regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+`), hidden,
		},
		{ // Telegram pairing code, logged with the request for it
			[]string{"pairing request"},
			regexp.MustCompile(`(\bcode=)[^\s"]+`), "${1}" + hidden,
		},
		{ // URL query
			[]string{"?", "&"},
			regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|api_key|apikey|key|secret|client_secret|signature|code|password)=)[^&\s"']+`),
			"${1}" + hidden,
		},
		{ // named values
			[]string{"token", "secret", "password", "api_key", "apikey"},
			regexp.MustCompile(`(?i)((?:access_token|refresh_token|api_key|apikey|client_secret|management_token|launcher_token|password|secret)["']?\s*[:=]\s*["']?)[^\s"'&,}*]{8,}`),
			"${1}" + hidden,
		},
		{
			[]string{"token"},
			regexp.MustCompile(`(?i)(token["']?\s*[:=]\s*["']?)[A-Za-z0-9._-]{20,}`), "${1}" + hidden,
		},
	}
)

// Clean makes a line of gateway output fit to keep: no colour codes, no tool
// result blobs, no credentials. ok is false for a line not to keep at all.
func Clean(line string) (cleaned string, ok bool) {
	if strings.ContainsRune(line, '\x1b') {
		line = ansiRe.ReplaceAllString(line, "")
	}
	// A login QR code (WhatsApp) links a device for whoever scans it.
	if strings.ContainsAny(line, "█▀▄") && strings.Trim(line, "█▀▄ ") == "" {
		return "", false
	}
	if strings.Contains(line, "result_b64") {
		line = resultRe.ReplaceAllString(line, "")
	}
	line = logger.Redact(line)
	lower := strings.ToLower(line)
	for _, r := range secretRules {
		if slices.ContainsFunc(r.hints, func(h string) bool { return strings.Contains(lower, h) }) {
			line = r.re.ReplaceAllString(line, r.with)
		}
	}
	if len(line) > maxLineBytes {
		cut := maxLineBytes
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut] + " ...[cut]"
	}
	return line, true
}
