package gatewaylog

import "bytes"

// MaxInputLine is the longest line a LineWriter passes on; the rest of a longer
// one is thrown away.
const MaxInputLine = 1 << 20

// LineWriter splits a process's output into whole lines. Writing never fails or
// stalls the process, however long a line is. Use one per stream.
type LineWriter struct {
	emit func(string)
	buf  []byte
}

// NewLineWriter returns a writer that calls emit for each line.
func NewLineWriter(emit func(string)) *LineWriter { return &LineWriter{emit: emit} }

func (w *LineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		w.buf = append(w.buf, part[:min(len(part), MaxInputLine-len(w.buf))]...)
		if i < 0 {
			return n, nil
		}
		w.emitBuffered()
		p = p[i+1:]
	}
}

// Flush passes on a last line that had no newline.
func (w *LineWriter) Flush() {
	if len(w.buf) > 0 {
		w.emitBuffered()
	}
}

func (w *LineWriter) emitBuffered() {
	w.emit(string(bytes.TrimSuffix(w.buf, []byte{'\r'})))
	if cap(w.buf) > 64<<10 {
		w.buf = nil
		return
	}
	w.buf = w.buf[:0]
}
