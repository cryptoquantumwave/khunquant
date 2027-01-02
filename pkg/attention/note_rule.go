package attention

import (
	"errors"
	"fmt"
)

// Rule names what the words of a model may not do. It is what a log line and a counter may
// say of a refused text, which itself goes nowhere.
type Rule string

const (
	RuleLength    Rule = "length"
	RulePlain     Rule = "plain_paragraph"
	RuleRole      Rule = "role_voice"
	RuleApproval  Rule = "approval_words"
	RuleAnswer    Rule = "asks_for_an_answer"
	RuleCode      Rule = "code"
	RuleLink      Rule = "link"
	RuleFigure    Rule = "figure"
	RuleWords     Rule = "number_in_words"
	RuleName      Rule = "name"
	RuleAlready   Rule = "already_so"
	RuleDirection Rule = "direction"
	RuleTime      Rule = "time"
	RuleLeftOut   Rule = "left_out"
	RuleTrade     Rule = "trade"
	RuleScript    Rule = "script"
	RuleUnseen    Rule = "unseen_news"
)

// rulePhrases tell a model which rule its words broke. They are fixed, so that nothing of the
// refused text comes back to it as an instruction.
var rulePhrases = map[Rule]string{
	RuleLength:    "it was too long",
	RulePlain:     "it was not one plain paragraph without line breaks, brackets or markup",
	RuleRole:      "it had a label before a colon, as if the system or somebody else spoke",
	RuleApproval:  "it used a word of approving, confirming, authorising or rejecting (in Thai อนุมัติ, ยืนยัน, ปฏิเสธ); use none, not even about a signal",
	RuleAnswer:    "it asked the owner to answer or to press something",
	RuleCode:      "it had something that looks like a code or a reference",
	RuleLink:      "it had a link, an address or a handle",
	RuleFigure:    "it had a figure that is not in the candidates; use only theirs, and work none out, not even a difference",
	RuleWords:     "it wrote a number in words or in unusual digits",
	RuleName:      "it named an asset, a pair or an exchange the candidates do not name",
	RuleAlready:   "it told as new what was so already",
	RuleDirection: "it said the opposite of the direction in the candidates",
	RuleTime:      "it had a time or a date that is not in the candidates, or a time in words; write one the way they do, such as 04:59, or leave it out",
	RuleLeftOut:   "it left out something that has to be in it; name the subject of every candidate that has one, and say of an order what the candidate says of it",
	RuleTrade:     "it did not say what became of the order the way the candidate does: bought or sold, placed or not, finished or not",
	RuleScript:    "it had a word in another writing system; write in Thai, with Latin letters only for names and symbols",
	RuleUnseen:    "it said something about the news that you were not told; say only that there is news and on what",
}

// Phrase says what was wrong, for the model that is asked once more.
func (r Rule) Phrase() string { return rulePhrases[r] }

// refusal is the error of a text that broke a rule. Its message may hold a piece of the text:
// log BrokenRule, not the error.
type refusal struct {
	rule Rule
	msg  string
}

func (r *refusal) Error() string { return r.msg }

func refuse(rule Rule, format string, args ...any) error {
	return &refusal{rule: rule, msg: fmt.Sprintf(format, args...)}
}

// BrokenRule is the rule a text was refused for, "" for any other error and for nil.
func BrokenRule(err error) Rule {
	var r *refusal
	if errors.As(err, &r) {
		return r.rule
	}
	return ""
}
