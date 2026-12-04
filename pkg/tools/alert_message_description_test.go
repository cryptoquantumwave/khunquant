package tools

import (
	"strings"
	"testing"
)

// The message of an alert is shown when it fires, labelled as the note set with the
// alert. The model must not use it for a prediction or an observation, which would be
// read as a fact long after it was written.
func TestAlertTools_MessageDescriptionKeepsNotesForTheOwner(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"set_price_alert":     NewSetPriceAlertTool(nil, nil).Parameters(),
		"set_indicator_alert": NewSetIndicatorAlertTool(nil, nil).Parameters(),
	} {
		props, _ := params["properties"].(map[string]any)
		msg, _ := props["message"].(map[string]any)
		desc, _ := msg["description"].(string)
		for _, want := range []string{"Leave it empty unless the owner asked", "Never write a prediction"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s: message description lacks %q: %q", name, want, desc)
			}
		}
	}
}
