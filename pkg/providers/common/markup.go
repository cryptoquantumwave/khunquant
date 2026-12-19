package common

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

const (
	gemmaCallOpen  = "<|tool_call>"
	gemmaCallClose = "<tool_call|>"
	gemmaStrQuote  = `<|"|>`
)

// RecoverMarkupToolCalls turns Gemma-style tool-call markup written as text
// into tool calls. It succeeds only when content holds one or more
// <|tool_call>call:NAME{...}<tool_call|> blocks (the arguments in braces or, as
// some models write them, in parentheses), every block names a tool in offered
// and parses into an argument object, and the text left outside the blocks has
// no markup of its own. Otherwise ok is false and nothing is recovered: a
// partly understood response is not acted on. rest is the text outside the
// blocks, trimmed.
func RecoverMarkupToolCalls(content string, offered []ToolDefinition) (calls []ToolCall, rest string, ok bool) {
	if !strings.Contains(content, gemmaCallOpen) {
		return nil, "", false
	}
	names := make(map[string]bool, len(offered))
	for _, t := range offered {
		if t.Function.Name != "" {
			names[t.Function.Name] = true
		}
	}
	var outside strings.Builder
	remaining := content
	for {
		i := strings.Index(remaining, gemmaCallOpen)
		if i < 0 {
			outside.WriteString(remaining)
			break
		}
		outside.WriteString(remaining[:i])
		body := remaining[i+len(gemmaCallOpen):]
		end := strings.Index(body, gemmaCallClose)
		if end < 0 {
			// An unterminated block is a call cut off by the end of generation
			// only when nothing follows it; arguments may have been truncated.
			return nil, "", false
		}
		name, args, good := parseGemmaCall(body[:end], names)
		if !good {
			return nil, "", false
		}
		calls = append(calls, newRecoveredCall(name, args))
		remaining = body[end+len(gemmaCallClose):]
	}
	if len(calls) == 0 {
		return nil, "", false
	}
	rest = strings.TrimSpace(outside.String())
	if proactive.ContainsMarkup(rest) {
		return nil, "", false
	}
	return calls, rest, true
}

// RecoverResponseToolCalls applies RecoverMarkupToolCalls to a response that
// has no structured tool calls: when its content is tool-call markup for tools
// that were offered in the request, the calls move into resp.ToolCalls and the
// content becomes what was written around them. A response that has tool calls,
// or whose markup cannot be recovered, is left as it is; the caller decides what
// to do with markup left in the content.
func RecoverResponseToolCalls(resp *LLMResponse, offered []ToolDefinition) {
	if resp == nil || len(resp.ToolCalls) > 0 || len(offered) == 0 {
		return
	}
	calls, rest, ok := RecoverMarkupToolCalls(resp.Content, offered)
	if !ok {
		return
	}
	resp.ToolCalls = calls
	resp.Content = rest
	if resp.FinishReason == "stop" || resp.FinishReason == "" {
		resp.FinishReason = "tool_calls"
	}
}

func newRecoveredCall(name string, args map[string]any) ToolCall {
	var b [6]byte
	_, _ = rand.Read(b[:])
	raw, _ := json.Marshal(args)
	return ToolCall{
		ID:        "call_md_" + hex.EncodeToString(b[:]),
		Type:      "function",
		Name:      name,
		Arguments: args,
		Function:  &FunctionCall{Name: name, Arguments: string(raw)},
	}
}

// parseGemmaCall parses "call:NAME{...}" or "call:NAME(...)" (surrounding
// whitespace allowed). name must be in allowed.
func parseGemmaCall(body string, allowed map[string]bool) (string, map[string]any, bool) {
	body = strings.TrimSpace(body)
	body, found := strings.CutPrefix(body, "call:")
	if !found {
		return "", nil, false
	}
	n := 0
	for n < len(body) && (body[n] == '_' || body[n] == '-' || body[n] == '.' ||
		unicode.IsLetter(rune(body[n])) || unicode.IsDigit(rune(body[n]))) {
		n++
	}
	name := body[:n]
	if name == "" || !allowed[name] {
		return "", nil, false
	}
	argText := strings.TrimSpace(body[n:])
	if argText == "" {
		return name, map[string]any{}, true // a call with no arguments
	}
	p := &gemmaParser{s: argText}
	v, good := p.value()
	if !good {
		return "", nil, false
	}
	p.skipSpace()
	if p.i != len(p.s) {
		return "", nil, false
	}
	args, isObj := v.(map[string]any)
	if !isObj || (argText[0] != '{' && argText[0] != '(') {
		return "", nil, false
	}
	return name, args, true
}

// gemmaParser reads Gemma 4's argument syntax: objects in {} (or () for a call),
// arrays in [], bare keys, strings in <|"|>...<|"|> or "...", numbers, true,
// false, null and, inside parentheses, bare words as strings.
type gemmaParser struct {
	s     string
	i     int
	depth int
}

const gemmaMaxDepth = 16

func (p *gemmaParser) skipSpace() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\n' || p.s[p.i] == '\t' || p.s[p.i] == '\r') {
		p.i++
	}
}

func (p *gemmaParser) value() (any, bool) {
	p.skipSpace()
	if p.i >= len(p.s) || p.depth > gemmaMaxDepth {
		return nil, false
	}
	switch c := p.s[p.i]; {
	case c == '{':
		return p.object('}')
	case c == '(':
		return p.object(')')
	case c == '[':
		return p.array()
	case strings.HasPrefix(p.s[p.i:], gemmaStrQuote):
		p.i += len(gemmaStrQuote)
		end := strings.Index(p.s[p.i:], gemmaStrQuote)
		if end < 0 {
			return nil, false
		}
		out := p.s[p.i : p.i+end]
		p.i += end + len(gemmaStrQuote)
		return out, true
	case c == '"':
		return p.quoted()
	}
	return p.bare()
}

func (p *gemmaParser) quoted() (any, bool) {
	start := p.i
	p.i++
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case '\\':
			p.i += 2
			continue
		case '"':
			p.i++
			var out string
			if err := json.Unmarshal([]byte(p.s[start:p.i]), &out); err != nil {
				return nil, false
			}
			return out, true
		}
		p.i++
	}
	return nil, false
}

// bare reads an unquoted word up to a separator: a number, true, false, null or
// a string.
func (p *gemmaParser) bare() (any, bool) {
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(",)}]", rune(p.s[p.i])) {
		if strings.HasPrefix(p.s[p.i:], "<|") || p.s[p.i] == '{' || p.s[p.i] == '[' || p.s[p.i] == '(' {
			return nil, false
		}
		p.i++
	}
	w := strings.TrimSpace(p.s[start:p.i])
	if w == "" {
		return nil, false
	}
	switch w {
	case "true":
		return true, true
	case "false":
		return false, true
	case "null":
		return nil, true
	}
	if f, err := strconv.ParseFloat(w, 64); err == nil && !strings.ContainsAny(w, "xXnNiI_") {
		return f, true
	}
	return w, true
}

func (p *gemmaParser) object(closer byte) (any, bool) {
	p.i++ // opener
	p.depth++
	defer func() { p.depth-- }()
	out := map[string]any{}
	for {
		p.skipSpace()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == closer {
			p.i++
			return out, true
		}
		var key string
		if p.s[p.i] == '"' {
			k, ok := p.quoted()
			if !ok {
				return nil, false
			}
			key, _ = k.(string)
		} else {
			start := p.i
			for p.i < len(p.s) && (p.s[p.i] == '_' || p.s[p.i] == '-' || p.s[p.i] == '.' ||
				unicode.IsLetter(rune(p.s[p.i])) || unicode.IsDigit(rune(p.s[p.i]))) {
				p.i++
			}
			key = p.s[start:p.i]
		}
		if key == "" {
			return nil, false
		}
		p.skipSpace()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return nil, false
		}
		p.i++
		v, ok := p.value()
		if !ok {
			return nil, false
		}
		out[key] = v
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
		}
	}
}

func (p *gemmaParser) array() (any, bool) {
	p.i++
	p.depth++
	defer func() { p.depth-- }()
	out := []any{}
	for {
		p.skipSpace()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == ']' {
			p.i++
			return out, true
		}
		v, ok := p.value()
		if !ok {
			return nil, false
		}
		out = append(out, v)
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
		}
	}
}
