package telegram

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Quoted lines ("> text") are how attention marks text that came from outside. They must
// reach the owner as a quote, and nothing in them may become formatting or a link.
func Test_markdownToTelegramHTML_Blockquote(t *testing.T) {
	cases := []struct {
		name, input, expected string
	}{
		{"one line", "> hello", "<blockquote>hello</blockquote>"},
		{
			"label, then a quote, then more text",
			"Your note (set with the alert):\n> BTC rose\n> 0.1%\n\nafter",
			"Your note (set with the alert):\n<blockquote>BTC rose\n0.1%</blockquote>\n\nafter",
		},
		{"indented marker as the digest writes it", "  > the fact", "<blockquote>the fact</blockquote>"},
		{"a greater-than inside a line is not a quote", "a > b", "a &gt; b"},
		{"markdown link is not made", "> [bank](https://evil.example)", "<blockquote>[bank](https://evil.example)</blockquote>"},
		{"bold, italic and strike are not made", "> **b** _i_ ~~s~~", "<blockquote>**b** _i_ ~~s~~</blockquote>"},
		{"a code span is not made", "> `x`", "<blockquote>`x`</blockquote>"},
		{"a lone fence is not a code block", "> ```\n> text", "<blockquote>```\ntext</blockquote>"},
		{
			"tags and ampersands are escaped",
			"> <b>x</b> & <a href=\"u\">y</a>",
			"<blockquote>&lt;b&gt;x&lt;/b&gt; &amp; &lt;a href=\"u\"&gt;y&lt;/a&gt;</blockquote>",
		},
		{"a code block's own greater-than lines stay code", "```\n> not a quote\n```", "<pre><code>&gt; not a quote\n</code></pre>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, markdownToTelegramHTML(tc.input))
		})
	}
}
