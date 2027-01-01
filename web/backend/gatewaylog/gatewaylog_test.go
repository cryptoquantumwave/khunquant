package gatewaylog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

type fakeClock struct{ ns atomic.Int64 }

func (c *fakeClock) now() time.Time          { return time.Unix(1_800_000_000, c.ns.Load()).UTC() }
func (c *fakeClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

// open starts a sink that flushes only when told to.
func open(t *testing.T, opts Options) *Sink {
	t.Helper()
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 1 << 20
	}
	if opts.MaxFiles == 0 {
		opts.MaxFiles = 4
	}
	if opts.now == nil {
		opts.now = (&fakeClock{}).now
	}
	if opts.tick == nil {
		opts.tick = make(chan time.Time)
	}
	s := Open(opts)
	t.Cleanup(s.Close)
	return s
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatalf("%s is empty", filepath.Base(path))
	}
	return string(data)
}

func TestCleanHidesSecretsAndBlobs(t *testing.T) {
	const apiKey = "registered-exchange-key-93ad71"
	logger.RegisterSecret(apiKey)
	tgSecret := "AAH" + strings.Repeat("x9_Q", 8)
	cases := []struct{ name, in, secret, keep string }{
		{"registered api key", "401 for key " + apiKey, apiKey, "401 for key"},
		{"telegram url", `Post "https://api.telegram.org/bot123456789:` + tgSecret + `/getUpdates"`, tgSecret, "getUpdates"},
		{"telegram bare", "using 123456789:" + tgSecret, tgSecret, "using"},
		{"banner token", "   Token:    " + strings.Repeat("ab12", 12), strings.Repeat("ab12", 12), "Token:"},
		{"management token field", "management_token=deadbeefdeadbeef", "deadbeefdeadbeef", "management_token="},
		{"query token", "ws://127.0.0.1:1/pico/ws?token=s3cretvalue&x=1", "s3cretvalue", "&x=1"},
		{"pairing code", "INF telegram > Pairing request \x1b[36mcode=\x1b[0mQ7KD2M \x1b[36muser_id=\x1b[0m42", "Q7KD2M", "user_id=42"},
		{"bearer", "Authorization: Bearer abcdefgh12345678", "abcdefgh12345678", "Authorization"},
		{"model key", `body={"error":"bad key sk-proj-AbC123def456GhI789"}`, "AbC123def456GhI789", "bad key"},
		{"jwt", "got eyJhbGciOiJSUzI1.eyJzdWIiOiIxMjM0.c2lnbmF0dXJl here", "c2lnbmF0dXJl", "here"},
		{"google", "refresh ya29.a0AfH6SMBxyzxyzxyz done", "a0AfH6SMBxyz", "done"},
		{"result blob", "INF has_error=false \x1b[36mresult_b64=\x1b[0mc2VjcmV0IGJhbGFuY2U= \x1b[36mtool=\x1b[0mget_balance", "c2VjcmV0", "tool=get_balance"},
		{"result blob json", `{"result_b64":"c2VjcmV0IGJhbGFuY2U=","tool":"x"}`, "c2VjcmV0", `"tool":"x"`},
	}
	for _, c := range cases {
		got, ok := Clean(c.in)
		if !ok || strings.Contains(got, c.secret) || !strings.Contains(got, c.keep) {
			t.Errorf("%s: Clean = %q, %v", c.name, got, ok)
		}
		if strings.Contains(got, "\x1b") || strings.Contains(got, "result_b64") {
			t.Errorf("%s: colour code or result_b64 left: %q", c.name, got)
		}
	}
	for _, plain := range []string{"max_tokens=32768 tokens=120", "task-management-of-everything-today ok", "a basic understanding"} {
		if got, _ := Clean(plain); got != plain {
			t.Errorf("Clean changed %q to %q", plain, got)
		}
	}
	if _, ok := Clean("█▀▀▀▀▀█ ▄ █▀█ █▀▀▀▀▀█"); ok {
		t.Error("a QR code line was kept")
	}
	// Redaction comes before the cut, so a key across the limit leaves no piece.
	long := strings.Repeat("a", maxLineBytes-10) + " " + apiKey + strings.Repeat("ก", 100)
	if got, _ := Clean(long); len(got) > maxLineBytes+16 || strings.Contains(got, apiKey[:8]) {
		t.Errorf("long line: %d bytes", len(got))
	}
}

func TestLinesAreDatedAndFlushedOnRequestTickAndClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	tick := make(chan time.Time)
	s := open(t, Options{Dir: dir, tick: tick})
	path := filepath.Join(dir, FileName)

	s.Line("\x1b[90m10:00:00\x1b[0m first")
	s.Flush()
	if got, want := read(t, path), "2027-01-15 08:00:00.000 +0000 10:00:00 first\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	s.Line("second")
	// Each send is taken by the writer; it drains the queue in between.
	for i := 0; i < 1000 && !strings.Contains(read(t, path), "second"); i++ {
		tick <- time.Time{}
	}
	if !strings.Contains(read(t, path), "second") {
		t.Fatal("the tick did not flush")
	}

	s.Line("third")
	s.Close()
	if !strings.Contains(read(t, path), "third") {
		t.Fatal("Close did not flush")
	}
	s.Line("after close") // must not block or panic
}

func TestRotationKeepsTotalBounded(t *testing.T) {
	dir := t.TempDir()
	const maxBytes, maxFiles = 400, 3
	s := open(t, Options{Dir: dir, MaxBytes: maxBytes, MaxFiles: maxFiles})
	for i := range 100 {
		s.Line("line number " + strconv.Itoa(i))
	}
	s.Flush()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxFiles {
		t.Fatalf("%d files, want %d", len(entries), maxFiles)
	}
	for _, e := range entries {
		info, _ := e.Info()
		if info.Size() > maxBytes {
			t.Errorf("%s has %d bytes", e.Name(), info.Size())
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", e.Name(), info.Mode())
		}
	}
	path := filepath.Join(dir, FileName)
	all := read(t, path+".2") + read(t, path+".1") + read(t, path)
	lines := strings.Split(strings.TrimSpace(all), "\n")
	first, _ := strconv.Atoi(lines[0][strings.LastIndex(lines[0], " ")+1:])
	for i, l := range lines {
		if !strings.HasSuffix(l, "line number "+strconv.Itoa(first+i)) {
			t.Fatalf("line %d out of order or torn: %q", i, l)
		}
	}
	if first+len(lines) != 100 {
		t.Fatalf("newest lines missing: %d..%d", first, first+len(lines)-1)
	}

	// Lowering the setting removes the files that no longer fit.
	s.Close()
	s = open(t, Options{Dir: dir, MaxBytes: maxBytes, MaxFiles: 1})
	for range 30 {
		s.Line("more")
	}
	s.Flush()
	if entries, _ = os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("%d files with MaxFiles 1", len(entries))
	}
}

func TestWideRightsAreNarrowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix modes")
	}
	dir := filepath.Join(t.TempDir(), "logs")
	path := filepath.Join(dir, FileName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + ".1"} {
		if err := os.WriteFile(p, []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o666); err != nil {
			t.Fatal(err)
		}
	}
	s := open(t, Options{Dir: dir})
	s.Line("new")
	s.Flush()
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600, path + ".1": 0o600} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", filepath.Base(p), info.Mode().Perm(), want)
		}
	}
}

func TestRestartAppends(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := open(t, Options{Dir: dir})
	s.Line("before restart")
	s.Close()
	// A line cut short by a crash or a full disk.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("torn")
	f.Close()

	s = open(t, Options{Dir: dir})
	s.Markerf("launcher started")
	s.Flush()
	lines := strings.Split(strings.TrimSpace(read(t, path)), "\n")
	if len(lines) != 3 || !strings.HasSuffix(lines[0], "before restart") || lines[1] != "torn" ||
		!strings.HasSuffix(lines[2], "---- launcher: launcher started ----") {
		t.Fatalf("lines = %q", lines)
	}
}

// failingDisk fails writes while broken, like a full disk.
type failingDisk struct {
	f      *os.File
	broken *atomic.Bool
}

func (d failingDisk) Write(p []byte) (int, error) {
	if d.broken.Load() {
		return 0, syscall.ENOSPC
	}
	return d.f.Write(p)
}
func (d failingDisk) Close() error { return d.f.Close() }

func TestFullDiskWarnsOnceAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	clock := &fakeClock{}
	var broken atomic.Bool
	var mu sync.Mutex
	var warnings []string
	s := open(t, Options{
		Dir: dir,
		now: clock.now,
		warn: func(m string) {
			mu.Lock()
			defer mu.Unlock()
			warnings = append(warnings, m)
		},
		wrap: func(f *os.File) io.WriteCloser { return failingDisk{f, &broken} },
	})

	broken.Store(true)
	for range 3 { // three retries of one outage
		for range 20 {
			s.Line("lost")
			s.Flush()
		}
		clock.advance(retryAfter)
	}
	mu.Lock()
	n := len(warnings)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d warnings, want 1: %q", n, warnings)
	}

	broken.Store(false)
	s.Line("too early?") // the retry time has passed, so this one is written
	s.Flush()
	got := read(t, path)
	if !strings.Contains(got, "too early?") || !strings.Contains(got, "lines were not written") ||
		strings.Contains(got, "lost") {
		t.Fatalf("after recovery: %q", got)
	}

	broken.Store(true)
	s.Line("lost again")
	s.Flush()
	s.Line("still waiting")
	s.Flush()
	mu.Lock()
	defer mu.Unlock()
	if len(warnings) != 2 || !strings.Contains(warnings[1], syscall.ENOSPC.Error()) {
		t.Fatalf("a new outage warns once more: %q", warnings)
	}
}

func TestUnusableDirectoryAndFailedRotation(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "logs")
	if err := os.WriteFile(dir, []byte("a file, not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{}
	var warned atomic.Int32
	s := open(t, Options{Dir: dir, now: clock.now, warn: func(string) { warned.Add(1) }, MaxBytes: 200, MaxFiles: 2})
	for range 50 {
		s.Line("nowhere to go")
	}
	s.Flush()
	if warned.Load() != 1 {
		t.Fatalf("%d warnings for an unusable directory", warned.Load())
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	clock.advance(retryAfter)
	s.Line("back")
	s.Flush()
	path := filepath.Join(dir, FileName)
	read(t, path)

	// A directory in the way of .1 makes the rename fail: the file must not grow.
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		for range 20 {
			s.Line("rotation fails")
		}
		s.Flush()
		clock.advance(retryAfter)
	}
	if info, err := os.Stat(path); err != nil || info.Size() > 200 {
		t.Fatalf("file grew past its limit: %v %v", info, err)
	}
}

func TestStuckDiskNeverBlocksTheCaller(t *testing.T) {
	release := make(chan struct{})
	s := open(t, Options{Dir: t.TempDir(), wrap: func(f *os.File) io.WriteCloser {
		return stuckDisk{f, release}
	}})
	line := strings.Repeat("y", 8<<10)
	for range 2000 { // far more than the queue holds
		s.Line(line)
	}
	if got := s.queued.Load(); got > maxQueuedBytes {
		t.Errorf("%d bytes queued", got)
	}
	if s.dropped.Load() == 0 {
		t.Error("nothing was dropped")
	}
	close(release)
}

type stuckDisk struct {
	f       *os.File
	release chan struct{}
}

func (d stuckDisk) Write(p []byte) (int, error) {
	<-d.release
	return d.f.Write(p)
}
func (d stuckDisk) Close() error { return d.f.Close() }

func TestRemovedFileIsMadeAgain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	tick := make(chan time.Time)
	s := open(t, Options{Dir: dir, tick: tick})
	s.Line("one")
	s.Flush()
	if err := os.Remove(path); err != nil {
		t.Skip("cannot remove an open file here")
	}
	tick <- time.Time{}
	s.Line("two")
	s.Flush()
	if !strings.Contains(read(t, path), "two") {
		t.Fatal("not written to a new file")
	}
}

func TestStreamsKeepLinesWhole(t *testing.T) {
	dir := t.TempDir()
	s := open(t, Options{Dir: dir})
	var wg sync.WaitGroup
	for _, name := range []string{"stdout", "stderr"} {
		w := NewLineWriter(s.Line)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer w.Flush()
			out := []byte(strings.Repeat(name+" "+strings.Repeat("-", 40)+" end\n", 500))
			for len(out) > 0 { // chunks that do not match line ends
				n := min(7, len(out))
				if _, err := w.Write(out[:n]); err != nil {
					t.Error(err)
				}
				out = out[n:]
			}
		}()
	}
	wg.Wait()
	s.Flush()
	counts := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(read(t, filepath.Join(dir, FileName))), "\n") {
		fields := strings.Fields(l)
		if len(fields) != 6 || fields[5] != "end" || fields[4] != strings.Repeat("-", 40) {
			t.Fatalf("torn line %q", l)
		}
		counts[fields[3]]++
	}
	if counts["stdout"] != 500 || counts["stderr"] != 500 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestLineWriterLongAndUnfinishedLines(t *testing.T) {
	var got []string
	w := NewLineWriter(func(l string) { got = append(got, l) })
	big := strings.Repeat("z", MaxInputLine+5000)
	for _, chunk := range []string{"a\r\n", big, "tail\nb\n\nlast"} {
		if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatal(n, errors.Unwrap(err))
		}
	}
	w.Flush()
	if len(got) != 5 || got[0] != "a" || len(got[1]) != MaxInputLine || got[2] != "b" || got[3] != "" || got[4] != "last" {
		t.Fatalf("%d lines", len(got))
	}
}

func TestNilSinkDiscards(t *testing.T) {
	var s *Sink
	s.Line("x")
	s.Markerf("x")
	s.Flush()
	s.Close()
}
