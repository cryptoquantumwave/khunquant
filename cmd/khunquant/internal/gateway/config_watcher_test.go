package gateway

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

func writeWatchedConfig(t *testing.T, path, model string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.ModelName = model
	if err := config.SaveConfig(path, cfg); err != nil {
		t.Errorf("SaveConfig: %v", err)
	}
}

// watcherUnderTest starts a fast watcher and returns a counter of its loads.
func watcherUnderTest(
	t *testing.T,
	debounce time.Duration,
	onLoad func(n int, path string),
) (path string, ch chan *config.Config, stop func(), loads func() int) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "config.json")
	writeWatchedConfig(t, path, "first")

	var mu sync.Mutex
	var count int
	ch, stopWatch := watchConfigFile(path, false, 10*time.Millisecond, debounce,
		func(p string) (*config.Config, error) {
			cfg, err := config.LoadConfig(p)
			mu.Lock()
			count++
			n := count
			mu.Unlock()
			if onLoad != nil {
				onLoad(n, p)
			}
			return cfg, err
		})
	stop = sync.OnceFunc(stopWatch)
	t.Cleanup(stop)
	return path, ch, stop, func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settle gives the watcher many ticks in which it could wrongly do something.
func settle() { time.Sleep(200 * time.Millisecond) }

func receiveModel(t *testing.T, ch chan *config.Config) string {
	t.Helper()
	select {
	case cfg := <-ch:
		return cfg.Agents.Defaults.ModelName
	case <-time.After(5 * time.Second):
		t.Fatal("no config delivered")
		return ""
	}
}

func assertNothingMore(t *testing.T, ch chan *config.Config) {
	t.Helper()
	settle()
	select {
	case cfg := <-ch:
		t.Fatalf("unexpected second config %q", cfg.Agents.Defaults.ModelName)
	default:
	}
}

func TestConfigWatcherDeliversNewestWhenReceiverBusy(t *testing.T) {
	path, ch, _, loads := watcherUnderTest(t, 20*time.Millisecond, nil)

	writeWatchedConfig(t, path, "second-save")
	waitFor(t, "first load", func() bool { return loads() == 1 && len(ch) == 1 })
	writeWatchedConfig(t, path, "third-save-newest")
	waitFor(t, "second load", func() bool { return loads() == 2 })
	settle()

	if got := receiveModel(t, ch); got != "third-save-newest" {
		t.Fatalf("delivered %q, want the newest config", got)
	}
	assertNothingMore(t, ch)
}

func TestConfigWatcherIgnoresInvalidSaveBetweenValidOnes(t *testing.T) {
	path, ch, _, loads := watcherUnderTest(t, 20*time.Millisecond, nil)

	writeWatchedConfig(t, path, "valid-one")
	waitFor(t, "first config", func() bool { return len(ch) == 1 })

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := loads()
	waitFor(t, "a load of the invalid file", func() bool { return loads() > before })
	settle()
	if len(ch) != 1 {
		t.Fatal("the waiting config was lost to an invalid file")
	}

	writeWatchedConfig(t, path, "valid-two-newer")
	waitFor(t, "the newer config", func() bool {
		select {
		case cfg := <-ch:
			if cfg.Agents.Defaults.ModelName == "valid-two-newer" {
				return true
			}
			return false
		default:
			return false
		}
	})
	assertNothingMore(t, ch)
}

func TestConfigWatcherSeesWriteDuringDebounceOnce(t *testing.T) {
	path, ch, _, loads := watcherUnderTest(t, 500*time.Millisecond, nil)

	writeWatchedConfig(t, path, "during-debounce-a")
	time.Sleep(100 * time.Millisecond) // noticed, now debouncing
	writeWatchedConfig(t, path, "during-debounce-bb")

	if got := receiveModel(t, ch); got != "during-debounce-bb" {
		t.Fatalf("delivered %q, want the newest config", got)
	}
	time.Sleep(700 * time.Millisecond)
	assertNothingMore(t, ch)
	if n := loads(); n != 1 {
		t.Fatalf("loaded %d times, want 1", n)
	}
}

func TestConfigWatcherSeesWriteDuringLoad(t *testing.T) {
	path, ch, _, loads := watcherUnderTest(t, 20*time.Millisecond, func(n int, path string) {
		if n == 1 {
			writeWatchedConfig(t, path, "written-while-loading")
		}
	})

	writeWatchedConfig(t, path, "loaded-first")

	if got := receiveModel(t, ch); got != "written-while-loading" {
		t.Fatalf("delivered %q, want the config written during the load", got)
	}
	assertNothingMore(t, ch)
	if n := loads(); n != 2 {
		t.Fatalf("loaded %d times, want 2", n)
	}
}

func TestConfigWatcherStopsWithFullChannel(t *testing.T) {
	path, ch, stop, _ := watcherUnderTest(t, 20*time.Millisecond, nil)

	writeWatchedConfig(t, path, "waiting")
	waitFor(t, "a waiting config", func() bool { return len(ch) == 1 })
	writeWatchedConfig(t, path, "waiting-newer")
	settle()

	done := make(chan struct{})
	go func() {
		defer close(done)
		stop()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not return")
	}
}

func TestConfigWatcherStopsDuringDebounce(t *testing.T) {
	path, _, stop, loads := watcherUnderTest(t, time.Minute, nil)

	writeWatchedConfig(t, path, "never-loaded")
	time.Sleep(100 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		defer close(done)
		stop()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not return")
	}
	if n := loads(); n != 0 {
		t.Fatalf("loaded %d times after stop", n)
	}
}
