// Package gatewaylog keeps the gateway's output in a size-bounded file, so that
// what happened is still there after a restart.
package gatewaylog

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// FileName is the current log file; older ones have .1, .2, ... appended.
const FileName = "gateway.log"

// MaxKeptFiles is the largest MaxFiles; rotated files up to here are cleaned up
// when the setting is lowered.
const MaxKeptFiles = 20

const (
	queueLen        = 4096
	maxQueuedBytes  = 1 << 20
	bufferSize      = 32 << 10
	flushEvery      = 2 * time.Second
	retryAfter      = time.Minute
	syncWaitTimeout = 2 * time.Second
	stampLayout     = "2006-01-02 15:04:05.000 -0700"
)

// Options configures a Sink. Only Dir, MaxBytes and MaxFiles are for callers
// outside tests.
type Options struct {
	Dir      string
	MaxBytes int64 // per file
	MaxFiles int   // the current file included

	now  func() time.Time
	tick <-chan time.Time
	warn func(string)
	wrap func(*os.File) io.WriteCloser
}

// Sink writes lines to the log file from one goroutine of its own, so a slow or
// broken disk never holds up the caller: lines that cannot be queued or written
// are counted and dropped. A nil Sink discards everything.
type Sink struct {
	opts    Options
	path    string
	queue   chan entry
	queued  atomic.Int64
	dropped atomic.Int64
	closed  atomic.Bool

	// owned by run
	file     io.WriteCloser
	info     fs.FileInfo
	buf      *bufio.Writer
	size     int64
	failedAt time.Time
	warned   bool
}

type entry struct {
	line []byte
	done chan struct{} // set for a flush or stop request
	stop bool
}

// Open starts a sink. It never fails: a file that cannot be opened is warned
// about once and tried again later.
func Open(opts Options) *Sink {
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.warn == nil {
		opts.warn = func(msg string) { log.Printf("Warning: %s", msg) }
	}
	opts.MaxFiles = max(1, min(opts.MaxFiles, MaxKeptFiles))
	var ticker *time.Ticker
	if opts.tick == nil {
		ticker = time.NewTicker(flushEvery)
		opts.tick = ticker.C
	}
	s := &Sink{opts: opts, path: filepath.Join(opts.Dir, FileName), queue: make(chan entry, queueLen)}
	go func() {
		s.run()
		if ticker != nil {
			ticker.Stop()
		}
	}()
	return s
}

// Line cleans and dates one line of output and queues it. It never blocks.
func (s *Sink) Line(line string) {
	if s == nil || s.closed.Load() {
		return
	}
	cleaned, ok := Clean(line)
	if !ok {
		return
	}
	data := []byte(s.stamp() + " " + cleaned + "\n")
	if s.queued.Add(int64(len(data))) > maxQueuedBytes {
		s.queued.Add(-int64(len(data)))
		s.dropped.Add(1)
		return
	}
	select {
	case s.queue <- entry{line: data}:
	default:
		s.queued.Add(-int64(len(data)))
		s.dropped.Add(1)
	}
}

// Markerf writes a line of the launcher's own.
func (s *Sink) Markerf(format string, args ...any) {
	s.Line("---- launcher: " + fmt.Sprintf(format, args...) + " ----")
}

// Flush puts everything queued so far on disk. It gives up after a while rather
// than hang on a stuck disk.
func (s *Sink) Flush() {
	if s == nil || s.closed.Load() {
		return
	}
	s.request(false)
}

// Close flushes and stops the sink.
func (s *Sink) Close() {
	if s == nil || s.closed.Swap(true) {
		return
	}
	s.request(true)
}

func (s *Sink) request(stop bool) {
	timeout := time.NewTimer(syncWaitTimeout)
	defer timeout.Stop()
	done := make(chan struct{})
	select {
	case s.queue <- entry{done: done, stop: stop}:
	case <-timeout.C:
		return
	}
	select {
	case <-done:
	case <-timeout.C:
	}
}

func (s *Sink) stamp() string { return s.opts.now().Format(stampLayout) }

func (s *Sink) run() {
	for {
		select {
		case e := <-s.queue:
			if e.done == nil {
				s.queued.Add(-int64(len(e.line)))
				s.noteDropped()
				if !s.write(e.line) {
					s.dropped.Add(1)
				}
				continue
			}
			s.noteDropped()
			s.flush()
			if e.stop {
				s.closeFile()
				close(e.done)
				return
			}
			close(e.done)
		case <-s.opts.tick:
			s.flush()
			s.followPath()
		}
	}
}

// noteDropped says in the file that lines are missing, once it takes lines again.
func (s *Sink) noteDropped() {
	n := s.dropped.Load()
	if n == 0 {
		return
	}
	note := fmt.Sprintf("%s ---- launcher: at least %d lines were not written ----\n", s.stamp(), n)
	if s.write([]byte(note)) {
		s.dropped.Add(-n)
	}
}

func (s *Sink) write(line []byte) bool {
	if !s.ready() {
		return false
	}
	if s.size > 0 && s.size+int64(len(line)) > s.opts.MaxBytes {
		if err := s.rotate(); err != nil {
			s.fail(err)
			return false
		}
		if !s.ready() {
			return false
		}
	}
	if _, err := s.buf.Write(line); err != nil {
		s.fail(err)
		return false
	}
	s.size += int64(len(line))
	return true
}

// ready opens the file if it is not open and it is time to try.
func (s *Sink) ready() bool {
	if s.file != nil {
		return true
	}
	if !s.failedAt.IsZero() && s.opts.now().Sub(s.failedAt) < retryAfter {
		return false
	}
	if err := s.open(); err != nil {
		s.fail(err)
		return false
	}
	s.failedAt = time.Time{}
	return true
}

// open makes the directory and files owner-only, also when they already exist.
func (s *Sink) open() error {
	if err := os.MkdirAll(s.opts.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(s.opts.Dir, 0o700); err != nil {
		return err
	}
	for i := 1; i < MaxKeptFiles; i++ {
		info, err := os.Lstat(s.rotated(i))
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
			continue // not a file of ours
		}
		if err != nil {
			return err
		}
		if i < s.opts.MaxFiles {
			err = os.Chmod(s.rotated(i), 0o600)
		} else {
			err = os.Remove(s.rotated(i))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", s.path)
	}
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err != nil {
		f.Close()
		return err
	}
	s.file, s.info, s.size = f, info, info.Size()
	if s.opts.wrap != nil {
		s.file = s.opts.wrap(f)
	}
	s.buf = bufio.NewWriterSize(s.file, bufferSize)
	// A write cut short (full disk, power loss) must not join the next line.
	last := make([]byte, 1)
	if s.size > 0 {
		if _, err := f.ReadAt(last, s.size-1); err == nil && last[0] != '\n' {
			_ = s.buf.WriteByte('\n')
			s.size++
		}
	}
	return nil
}

func (s *Sink) rotated(i int) string { return fmt.Sprintf("%s.%d", s.path, i) }

func (s *Sink) rotate() error {
	if err := s.buf.Flush(); err != nil {
		return err
	}
	s.closeFile()
	if s.opts.MaxFiles == 1 {
		return os.Remove(s.path)
	}
	for i := s.opts.MaxFiles - 1; i >= 1; i-- {
		from := s.path
		if i > 1 {
			from = s.rotated(i - 1)
		}
		if err := os.Rename(from, s.rotated(i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Sink) flush() {
	if s.file == nil || s.buf.Buffered() == 0 {
		return
	}
	if err := s.buf.Flush(); err != nil {
		s.fail(err)
		return
	}
	s.warned = false
}

// followPath reopens when the file was removed or moved by someone else.
func (s *Sink) followPath() {
	if s.file == nil {
		return
	}
	if now, err := os.Stat(s.path); err != nil || !os.SameFile(now, s.info) {
		s.closeFile()
	}
}

// fail warns once per outage and leaves the file alone until retryAfter.
func (s *Sink) fail(err error) {
	if !s.warned {
		s.warned = true
		s.opts.warn(fmt.Sprintf("the gateway log file cannot be written, trying again later: %v", err))
	}
	s.closeFile()
	s.failedAt = s.opts.now()
}

// closeFile drops whatever is still buffered; callers flush first.
func (s *Sink) closeFile() {
	if s.file != nil {
		_ = s.file.Close()
	}
	s.file, s.buf, s.info = nil, nil, nil
}
