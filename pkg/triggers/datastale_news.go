package triggers

import (
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
)

// newsSource is the name of the news source in the world model.
const newsSource = "news"

// newsStaleText words the outage of the news source. No price alert depends on it, and what
// the owner can do about it is about the way it searches, so it shares no sentence with the
// exchange data. reason is one of perception.NewsSearch*, NewsModelSearch* and NewsNoSearch; any other is not quoted.
func newsStaleText(thai bool, reason string, lastOK, at time.Time) (title, detail, facts string) {
	why := say(thai, "the web searches keep failing", "ค้นหาเว็บไม่สำเร็จหลายรอบติดกัน")
	step := say(thai,
		"Check the search provider's key and quota, or set up another one such as Brave or Tavily, "+
			"in the console under Config, Raw Config (tools.web).",
		"ตรวจ key และโควตาของผู้ให้บริการค้นหา หรือตั้งค่าเจ้าอื่น เช่น Brave หรือ Tavily "+
			"ในคอนโซลที่ Config, Raw Config (tools.web)")
	switch reason {
	case perception.NewsSearchRefused:
		why = say(thai, reason, "ผู้ให้บริการค้นหาไม่รับการค้นหาอัตโนมัติ")
		step = say(thai,
			"Set up another search provider, such as Brave or Tavily, in the console under Config, Raw Config (tools.web).",
			"ตั้งค่าผู้ให้บริการค้นหาเจ้าอื่น เช่น Brave หรือ Tavily ในคอนโซลที่ Config, Raw Config (tools.web)")
	case perception.NewsModelSearchFailed:
		why = say(thai, "your model's own web search keeps failing", "โมเดลของคุณค้นหาเว็บไม่สำเร็จหลายรอบติดกัน")
		step = say(thai,
			"The search runs on the model account I answer you with, so it needs no search key. Check that I still "+
				"answer in chat; if I don't, check that account's usage limit, and its login in the console under Credentials.",
			"การค้นหาใช้บัญชีโมเดลเดียวกับที่ผมใช้ตอบคุณ จึงไม่ต้องมี key ของผู้ให้บริการค้นหา ลองดูว่าผมยังตอบในแชตได้ไหม "+
				"ถ้าไม่ได้ ให้ตรวจโควตาของบัญชีนั้น และการล็อกอินในคอนโซลที่ Credentials")
	case perception.NewsModelSearchEmpty:
		why = say(thai, "your model searches the web but names no links for any of your assets",
			"โมเดลของคุณค้นหาเว็บได้ แต่ไม่ให้ลิงก์ของสินทรัพย์ใดเลย")
		step = say(thai,
			"Your model needs no search key, but a search provider can serve as a second way: set one up, such as Brave or "+
				"Tavily, in the console under Config, Raw Config (tools.web).",
			"โมเดลไม่ต้องใช้ key สำหรับค้นหา แต่ตั้งผู้ให้บริการค้นหาไว้เป็นทางสำรองได้ เช่น Brave หรือ Tavily "+
				"ในคอนโซลที่ Config, Raw Config (tools.web)")
	case perception.NewsNoSearch:
		why = say(thai, "your model's account doesn't let it search the web, and no search provider is set up",
			"บัญชีโมเดลของคุณไม่เปิดให้ค้นหาเว็บ และยังไม่ได้ตั้งผู้ให้บริการค้นหาไว้")
		step = say(thai,
			"Set up a search provider, such as Brave or Tavily, in the console under Config, Raw Config (tools.web).",
			"ตั้งค่าผู้ให้บริการค้นหา เช่น Brave หรือ Tavily ในคอนโซลที่ Config, Raw Config (tools.web)")
	case perception.NewsSearchEmpty:
		why = say(thai, "the web searches find no links for any of your assets", "ค้นหาหลายรอบแล้วไม่เจอลิงก์ของสินทรัพย์ใดเลย")
	}
	worked := say(thai, "No news search has worked since I started.", "ตั้งแต่เริ่มระบบยังค้นหาข่าวไม่สำเร็จเลยครับ")
	if !lastOK.IsZero() {
		worked = say(thai, "It last worked at "+localStamp(lastOK, at)+".", "ทำงานได้ล่าสุดเมื่อ "+localStamp(lastOK, at)+" ครับ")
	}
	return say(thai, "News isn't working: "+why+".", "ข่าวใช้งานไม่ได้ครับ "+why),
		strings.Join([]string{
			worked,
			say(thai, "What to try: ", "สิ่งที่ลองทำได้: ") + step,
			say(thai, "You won't get news about your assets until it works again.", "ระหว่างนี้จะยังไม่มีข่าวเกี่ยวกับสินทรัพย์ของคุณครับ"),
		}, "\n"),
		factsLine(sourceNoun(thai, newsSource), say(thai, "not working", "ใช้งานไม่ได้"), why)
}
