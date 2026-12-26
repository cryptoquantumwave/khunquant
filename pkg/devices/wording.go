package devices

import (
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/devices/events"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// kindNames is what a model is told of a device: a closed word. All the rest of an event is
// what the device says of itself.
var kindNames = map[events.Kind]string{events.KindUSB: "USB ", events.KindBluetooth: "Bluetooth ", events.KindPCI: "PCI "}

// message is the notice of ev. Its English text is events.DeviceEvent.FormatMessage.
func message(thai bool, ev *events.DeviceEvent) wording.Message {
	m := wording.Message{Kind: wording.System, Text: ev.FormatMessage(), Per: "devices"}
	name := strings.TrimSpace(ev.Vendor + " " + ev.Product)
	fields := []wording.Field{{Label: "Device:", Text: name}, {Label: "Capabilities:", Text: ev.Capabilities}, {Label: "Serial:", Text: ev.Serial}}
	gone := ev.Action == events.ActionRemove
	m.Facts = "a " + kindNames[ev.Kind] + "device was connected"
	if gone {
		m.Facts = "a " + kindNames[ev.Kind] + "device was disconnected"
	}
	if thai {
		what := "เชื่อมต่อแล้ว"
		if gone {
			what = "ถูกถอดออกแล้ว"
		}
		m.Facts = "อุปกรณ์ " + kindNames[ev.Kind] + what
		m.Text = "🔌 อุปกรณ์" + what + "\n\nประเภท: " + string(ev.Kind) + "\n"
		for i, label := range []string{"อุปกรณ์:", "ความสามารถ:", "หมายเลขเครื่อง:"} {
			fields[i].Label = label
			if fields[i].Text != "" {
				m.Text += label + " " + fields[i].Text + "\n"
			}
		}
	}
	for _, f := range fields {
		if f.Text != "" {
			m.Outside = append(m.Outside, f)
		}
	}
	m.Say = [][]string{{"connected", "plugged", "attached", "เชื่อมต่อแล้ว", "เสียบ", "ต่อเข้า"}}
	if gone {
		m.Say = [][]string{{"disconnected", "unplugged", "removed", "gone", "ถอด", "หลุด", "ตัดการเชื่อมต่อ", "ดึงออก"}}
	}
	return m
}
