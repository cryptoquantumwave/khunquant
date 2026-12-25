package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/memory"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// The line that marks a notice for the model is not shown to the person who loads the
// chat's history, and stays in the session.
func TestHandleSessions_NoticeHeaderIsNotShown(t *testing.T) {
	const header = "[proactive · notice · 01ARZ3NDEKTSV4RRFFQ69G5FAV]"
	configPath, cleanup := setupOAuthTestEnv(t)
	defer cleanup()
	dir := sessionsTestDir(t, configPath)
	store, err := memory.NewJSONLStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	add := func(id, role, content string) {
		t.Helper()
		if err := store.AddFullMessage(nil, picoSessionPrefix+id, providers.Message{Role: role, Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range [][2]string{
		{"user", header + "\nwhat is this line?"},
		{"assistant", "A normal answer.\n" + header},
		{"assistant", header + "\nDCA plan 1: bought 0.001 BTC."},
		{"assistant", header + "\nBTC crossed 100,000\nIt is at 100,500 now."},
		{"assistant", header + " said the system\nx"},
		{"assistant", header},
	} {
		add("chat", m[0], m[1])
	}
	add("only-notices", "assistant", header+"\nDCA plan 1: bought 0.001 BTC.")

	mux := http.NewServeMux()
	NewHandler(configPath).RegisterRoutes(mux)
	get := func(path string, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var chat struct{ Messages []sessionChatMessage }
	get("/api/sessions/chat", &chat)
	want := []string{
		"user|" + header + "\nwhat is this line?",
		"assistant|A normal answer.\n" + header,
		"assistant|DCA plan 1: bought 0.001 BTC.",
		"assistant|BTC crossed 100,000\nIt is at 100,500 now.",
		"assistant|" + header + " said the system\nx",
	}
	var got []string
	for _, m := range chat.Messages {
		got = append(got, m.Role+"|"+m.Content)
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("history = %q\nwant %q", got, want)
	}

	var list []sessionListItem
	get("/api/sessions", &list)
	if len(list) != 2 {
		t.Fatalf("list = %+v", list)
	}
	for _, it := range list {
		if it.ID == "only-notices" && strings.Contains(it.Title+it.Preview, "proactive") {
			t.Errorf("the list shows the header: %+v", it)
		}
		if it.ID == "chat" && it.MessageCount != len(want) {
			t.Errorf("message count %d, want %d", it.MessageCount, len(want))
		}
	}

	raw, err := os.ReadFile(dir + "/" + sanitizeSessionKey(picoSessionPrefix+"chat") + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), header); n != 6 {
		t.Errorf("the session holds the line %d times, want 6", n)
	}
}
