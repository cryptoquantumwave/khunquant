package triggers

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// An account that is shut with its market (perception.FailMarketClosed) is left
// out of the figures like any other, but it is no news: it gets no notice of its
// own, going or coming, and is not recorded as said.
//
// Accounts that cannot be read. While some account of the portfolio is read, the
// ones left out are named by data_stale in their own notices: each once, all that
// are first seen together in one message, and once more when they come back. While
// none is read, the source's own notice names them instead.

const (
	// staleAccountRepeat is how soon after a notice about an account another one
	// about it may follow.
	staleAccountRepeat = 24 * time.Hour
	// maxAccountLines bounds the lines of a notice that are about one account each,
	// and maxTitleAccounts the names in a title.
	maxAccountLines  = 4
	maxTitleAccounts = 3
)

// staleAccount is what was said about one account.
type staleAccount struct {
	Out bool  `json:"o,omitempty"` // said to be unreadable, not yet said to be back
	At  int64 `json:"at"`          // when it was last said to be unreadable, unix ms
}

// accountNotices returns the notices about single accounts. sourceFired says that
// the portfolio source's own notice went out in this evaluation, and recovery, when
// not nil, is the evidence of its "is back": what those say is not said a second
// time. The accounts that returned with the source are listed in recovery.
func (t *dataStale) accountNotices(
	v worldmodel.View, s *staleState, sourceFired bool, recovery map[string]any, now time.Time,
) []proactive.Candidate {
	if s.S[worldmodel.PortfolioSource].Stale {
		if sourceFired {
			sv, _ := v.SourceState(worldmodel.PortfolioSource)
			for _, a := range failedAccounts(sv) {
				s.setAccount(a, staleAccount{Out: true, At: now.UnixMilli()})
			}
		}
		return nil
	}
	pf, ok := v.Portfolio()
	if !ok {
		return nil
	}
	var fresh, back []string
	for _, name := range accountKeysOf(s.A) {
		a := s.A[name]
		newer := pf.At.After(time.UnixMilli(a.At))
		switch {
		case a.Out && newer && slices.Contains(pf.Read, name):
			a.Out = false
			s.A[name] = a
			back = append(back, name)
		case slices.Contains(pf.Missing, name):
		case a.Out && newer:
			delete(s.A, name) // no longer configured: not "back"
		case !a.Out && now.Sub(time.UnixMilli(a.At)) >= staleAccountRepeat:
			delete(s.A, name)
		}
	}
	for _, name := range notClosed(pf.Missing, pf.MissingClasses) {
		a := s.A[name]
		if a.Out || (a.At != 0 && now.Sub(time.UnixMilli(a.At)) < staleAccountRepeat) {
			continue
		}
		if s.setAccount(name, staleAccount{Out: true, At: now.UnixMilli()}) {
			fresh = append(fresh, name)
		}
	}
	if recovery != nil && len(back) > 0 {
		// The digest prints the sentence with the source's "is back".
		recovery["back_line"], _ = t.accountsBackText(back)
		recovery["accounts_back"], back = back, nil
	}
	var out []proactive.Candidate
	if len(fresh) > 0 {
		s.AN++
		out = append(out, t.accountsOutCandidate(fresh, pf.MissingClasses, s.AN, now))
		t.cfg.stats().StaleFired.Add(1)
	}
	if len(back) > 0 {
		s.AN++
		out = append(out, t.accountsBackCandidate(back, s.AN, now))
		t.cfg.stats().StaleRecovered.Add(1)
	}
	return out
}

// notClosed is the accounts that fail for a reason other than a closed market.
func notClosed(accounts []string, classes map[string]perception.FailureClass) []string {
	var out []string
	for _, a := range accounts {
		if classes[a] != perception.FailMarketClosed {
			out = append(out, a)
		}
	}
	return out
}

// failedAccounts is the source's failing accounts that are a fault.
func failedAccounts(sv worldmodel.SourceView) []string {
	return notClosed(sv.Failed, sv.FailedClasses)
}

// setAccount records what was said about an account; false when the table is full.
func (s *staleState) setAccount(name string, a staleAccount) bool {
	if _, ok := s.A[name]; !ok && len(s.A) >= worldmodel.MaxFailedNames {
		return false
	}
	if s.A == nil {
		s.A = map[string]staleAccount{}
	}
	s.A[name] = a
	return true
}

func accountKeysOf(m map[string]staleAccount) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// accountText is how the owner reads an account key: "OKX Main (OKX)".
func accountText(key string) string {
	provider, account, ok := strings.Cut(perception.DisplayAccountKey(key), "/")
	if !ok {
		return providerName(provider)
	}
	return account + " (" + providerName(provider) + ")"
}

// accountNames lists at most limit accounts, then how many more there are.
func accountNames(thai bool, keys []string, limit int) string {
	shown := keys[:min(len(keys), limit)]
	names := make([]string, len(shown))
	for i, k := range shown {
		names[i] = accountText(k)
	}
	list := strings.Join(names, ", ")
	if n := len(keys) - len(shown); n > 0 {
		list += say(thai, " and "+fmtFixed(float64(n), 0)+" more", " และอีก "+fmtFixed(float64(n), 0)+" บัญชี")
	}
	return list
}

// reasonAndFix is why an account could not be read and the one thing to do about it.
func reasonAndFix(thai bool, class perception.FailureClass, account string) (string, string) {
	provider, _, _ := strings.Cut(account, "/")
	switch class {
	case perception.FailKeyRejected:
		return say(thai, "the API key was refused", "API key ใช้ไม่ได้"), say(thai,
			"check its expiry and allowed IPs, or save a new key in the console",
			"ตรวจวันหมดอายุและ IP ที่อนุญาต หรือใส่ key ใหม่ในคอนโซล")
	case perception.FailNeedsReauth:
		reason := say(thai, "the login has expired", "การเข้าสู่ระบบหมดอายุ")
		// Webull has a reconnect tool the chat can run (webull_reconnect).
		if strings.EqualFold(provider, "webull") {
			return reason, say(thai, "ask me in chat to reconnect Webull, then approve it in the app",
				"บอกผมในแชทให้เชื่อมต่อ Webull ใหม่ แล้วกดอนุมัติในแอป")
		}
		return reason, say(thai, "sign in to this account again", "เข้าสู่ระบบบัญชีนี้ใหม่")
	case perception.FailNotPermitted:
		return say(thai, "access is refused for this user", "ผู้ใช้นี้ไม่ได้รับอนุญาต"), say(thai,
			"ask the exchange or broker to allow API access", "ติดต่อกระดานเทรดหรือโบรกเกอร์ให้เปิดสิทธิ์ใช้ API")
	case perception.FailRateLimited:
		return say(thai, "too many requests", "เรียกใช้ถี่เกินไป"), say(thai,
			"stop other programs using the same key", "ปิดโปรแกรมอื่นที่ใช้ API key เดียวกัน")
	case perception.FailUnreachable:
		return say(thai, "the exchange isn't answering", "กระดานเทรดไม่ตอบกลับ"), say(thai,
			"it usually clears by itself; if it doesn't, check this device's internet",
			"มักหายเอง ถ้ายังไม่หายให้ตรวจอินเทอร์เน็ตของเครื่องนี้")
	}
	return say(thai, "the reason isn't clear", "ยังไม่ทราบสาเหตุ"), say(thai,
		"look in the gateway log", "ดูในบันทึกของ gateway")
}

func accountLine(thai bool, account string, class perception.FailureClass) string {
	if class == perception.FailMarketClosed {
		return "• " + accountText(account) + ": " + say(thai,
			"the market is closed. It will be read again when it opens.",
			"ตลาดปิดอยู่ จะอ่านได้อีกครั้งเมื่อตลาดเปิด")
	}
	reason, fix := reasonAndFix(thai, class, account)
	if thai {
		return "• " + accountText(account) + ": " + reason + " วิธีแก้: " + fix
	}
	return "• " + accountText(account) + ": " + reason + ". Fix: " + fix + "."
}

// accountLines is one line per account, as many as fit maxAccountLines and budget
// characters, and then one that says how many are not listed.
func accountLines(
	thai bool, accounts []string, classes map[string]perception.FailureClass, budget int,
) []string {
	const moreRunes = 40 // room for the closing line
	var out []string
	used := 0
	for i, a := range accounts {
		line := accountLine(thai, a, classes[a])
		n := utf8.RuneCountInString(line) + 1
		last := i == len(accounts)-1
		if (!last && (len(out) >= maxAccountLines-1 || used+n > budget-moreRunes)) || (last && used+n > budget) {
			rest := fmtFixed(float64(len(accounts)-i), 0)
			return append(out, say(thai, "and "+rest+" more.", "และอีก "+rest+" บัญชี"))
		}
		out = append(out, line)
		used += n
	}
	return out
}

func (t *dataStale) accountsOutCandidate(
	accounts []string, classes map[string]perception.FailureClass, n int, at time.Time,
) proactive.Candidate {
	thai := t.cfg.isThai()
	one := len(accounts) == 1
	names := accountNames(thai, accounts, maxTitleAccounts)
	count := fmtFixed(float64(len(accounts)), 0)
	var title, footer string
	switch {
	case thai && one:
		title = "ผมอ่านบัญชี " + names + " ไม่ได้ครับ"
		footer = "บัญชีอื่นผมยังดูให้อยู่ครับ ยอดพอร์ตจะไม่รวมบัญชีนี้"
	case thai:
		title = "ผมอ่าน " + count + " บัญชีไม่ได้ครับ: " + names
		footer = "บัญชีอื่นผมยังดูให้อยู่ครับ ยอดพอร์ตจะไม่รวมบัญชีเหล่านี้"
	case one:
		title = "I can't read " + names + "."
		footer = "I'm still watching your other accounts. Portfolio figures leave this one out."
	default:
		title = "I can't read " + count + " accounts: " + names + "."
		footer = "I'm still watching your other accounts. Portfolio figures leave these out."
	}
	lines := accountLines(thai, accounts, classes, proactive.MaxDetailRunes-utf8.RuneCountInString(footer))
	return proactive.Candidate{
		DedupKey: StaleAccountsKey(n),
		Severity: proactive.SeverityWarning, Salience: 0.6, Subject: "source:" + worldmodel.PortfolioSource,
		Title: clipTitle(title), Detail: strings.Join(append(lines, footer), "\n"),
		Facts:    factsLine(say(thai, "Accounts I can't read: ", "บัญชีที่อ่านไม่ได้: ") + count),
		Evidence: map[string]any{"source": worldmodel.PortfolioSource, "accounts_out": accounts},
		Trust:    proactive.TrustSystem, Compose: proactive.ComposeTemplate, DedupWindow: staleWindow, At: at,
	}
}

// accountsBackText is the title and detail that say the accounts can be read again.
func (t *dataStale) accountsBackText(accounts []string) (title, detail string) {
	thai := t.cfg.isThai()
	one := len(accounts) == 1
	names := accountNames(thai, accounts, maxTitleAccounts)
	count := fmtFixed(float64(len(accounts)), 0)
	switch {
	case thai && one:
		title, detail = "ผมกลับมาอ่านบัญชี "+names+" ได้แล้วครับ", "ยอดพอร์ตรวมบัญชีนี้แล้วครับ"
	case thai:
		title, detail = "ผมกลับมาอ่าน "+count+" บัญชีได้แล้วครับ: "+names, "ยอดพอร์ตรวมบัญชีเหล่านี้แล้วครับ"
	case one:
		title, detail = "I can read "+names+" again.", "Portfolio figures include it again."
	default:
		title, detail = "I can read "+count+" accounts again: "+names+".", "Portfolio figures include them again."
	}
	return title, detail
}

func (t *dataStale) accountsBackCandidate(accounts []string, n int, at time.Time) proactive.Candidate {
	title, detail := t.accountsBackText(accounts)
	return proactive.Candidate{
		DedupKey: StaleAccountsBackKey(n),
		Severity: proactive.SeverityInfo, Salience: 0.2, Subject: "source:" + worldmodel.PortfolioSource,
		Title: clipTitle(title), Detail: detail,
		Facts:    factsLine(say(t.cfg.isThai(), "Readable again: ", "กลับมาอ่านได้: ") + accountNames(t.cfg.isThai(), accounts, maxTitleAccounts)),
		Evidence: map[string]any{"source": worldmodel.PortfolioSource, "accounts_back": accounts},
		Trust:    proactive.TrustSystem, Compose: proactive.ComposeTemplate, DedupWindow: staleRecoveredWindow, At: at,
	}
}
