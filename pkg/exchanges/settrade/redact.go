package settrade

import (
	"net/url"
	"regexp"
	"strings"
)

// Settrade's refusals quote the key id and user name they refused, and an error of
// this package is logged, stored in snapshot warnings and returned to the model.
// Every response text and transport error text passes through redact before it
// becomes part of an error.

const redacted = "[REDACTED]"

// namedCredentialRe matches the fields of a refusal that name a credential, whether
// or not the value is one this client holds.
var namedCredentialRe = regexp.MustCompile(`(?i)\b(ApiKey|Username)\[[^\]]*\]`)

// redact removes credentials from s: the configured ones, the tokens and signature
// of the request it answers (access, body), and those the client holds. auth is
// doRequest's: the login and refresh calls run with c.mu already held.
func (c *SettradeClient) redact(s string, auth bool, access string, body any) string {
	s = namedCredentialRe.ReplaceAllString(s, "${1}"+redacted)

	if auth {
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	secrets := []string{c.cfg.APIKey.String(), c.cfg.Secret.String(), access, c.accessToken, c.refreshToken}
	switch b := body.(type) {
	case loginRequest:
		secrets = append(secrets, b.Signature)
	case refreshRequest:
		secrets = append(secrets, b.RefreshToken)
	}
	for _, v := range secrets {
		if v == "" {
			continue
		}
		// As sent, as a URL query holds it, and as a JSON string may escape it.
		for _, form := range []string{v, url.QueryEscape(v), strings.ReplaceAll(v, "/", `\/`)} {
			s = strings.ReplaceAll(s, form, redacted)
		}
	}
	// The PIN is short and numeric: only where it stands alone.
	if pin := c.cfg.PIN.String(); pin != "" {
		s = regexp.MustCompile(`\b`+regexp.QuoteMeta(pin)+`\b`).ReplaceAllString(s, redacted)
	}
	return s
}

// redactedError is a transport error whose text held a credential. The cause stays
// reachable to errors.Is and errors.As; its text must not be used.
type redactedError struct {
	text  string
	cause error
}

func (e *redactedError) Error() string { return e.text }

func (e *redactedError) Unwrap() error { return e.cause }
