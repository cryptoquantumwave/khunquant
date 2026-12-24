//go:build !windows

package supervisor

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The process after the stopped one replaces it on the instance, and the watcher records
// nothing for a process that was replaced: stop must not return before it has recorded
// the exit, however late it runs.
func TestInstance_StopWaitsForTheRecordedExit(t *testing.T) {
	const ignoreTerm = `trap "" TERM; echo up; while :; do sleep 0.05; done`
	for _, tc := range []struct {
		name, script string
		mode         RestartMode
		grace        time.Duration
		gone         bool // it ends by itself before stop is called
		code         int
		reason       ExitReason
	}{
		{"already gone", "exit 3", RestartGraceful, time.Minute, true, 3, ExitLockInvariant},
		{"graceful", "exec sleep 60", RestartGraceful, time.Minute, false, 128 + int(syscall.SIGTERM), ExitStopped},
		{"grace runs out", ignoreTerm, RestartGraceful, 50 * time.Millisecond, false, exitSIGKILL, ExitKilled},
		{"kill", "exec sleep 60", RestartKill, time.Minute, false, exitSIGKILL, ExitKilled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			p, err := spawn("/bin/sh", []string{"-c", tc.script}, nil, home)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if !closed(p.exited) {
					killGroup(p.cmd.Process.Pid)
				}
			})
			if tc.script == ignoreTerm {
				waitFor(t, "the trap", func() bool { return readFile(t, filepath.Join(home, logName)) != "" })
			}
			if tc.gone {
				<-p.exited
			}
			in := &instance{home: home, p: p, state: StateRunning}
			stopped := make(chan error, 1)
			go func() { stopped <- in.stop(tc.mode, tc.grace) }()
			<-p.exited
			select {
			case <-stopped:
				t.Error("stop returned before the exit was recorded")
				stopped <- nil
			case <-time.After(100 * time.Millisecond):
			}
			go in.watch(p) // the late watcher
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			if got := in.info(); got.LastExit == nil || *got.LastExit != tc.code || got.ExitReason != tc.reason || got.State != StateExited {
				t.Errorf("recorded %+v, want exited with %d %s", got, tc.code, tc.reason)
			}
		})
	}
}
