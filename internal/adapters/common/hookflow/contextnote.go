package hookflow

import (
	"bytes"
	"io"
)

// WithContextNote merges note into the hook's one answer line: the first
// line written through the returned writer carries it as additionalContext
// (bounded by maxBytes when the tool limits its output; 0 for none), and if
// nothing has been written when finish runs, finish writes a line carrying
// only the note. Writes pass straight through, with their own errors, so a
// gate's answer is never held back. finish must run once, after everything
// else has written.
func WithContextNote(stdout io.Writer, hook, note string, maxBytes int) (io.Writer, func()) {
	if note == "" || stdout == nil {
		return stdout, func() {}
	}
	w := &contextNoteWriter{w: stdout, hook: hook, note: note, maxBytes: maxBytes}
	return w, func() {
		if w.merged {
			return
		}
		w.merged = true
		if line := w.attach(nil); len(line) > 0 {
			_, _ = stdout.Write(append(line, '\n'))
		}
	}
}

type contextNoteWriter struct {
	w        io.Writer
	hook     string
	note     string
	maxBytes int
	merged   bool
}

func (r *contextNoteWriter) Write(p []byte) (int, error) {
	if r.merged || len(bytes.TrimSpace(p)) == 0 {
		return r.w.Write(p)
	}
	r.merged = true
	line := r.attach(bytes.TrimSpace(p))
	if line == nil {
		return r.w.Write(p)
	}
	if _, err := r.w.Write(append(line, '\n')); err != nil {
		return 0, err
	}
	return len(p), nil
}

// attach is line with the note added, or nil when it cannot be added within
// maxBytes (the line then goes out as it was).
func (r *contextNoteWriter) attach(line []byte) []byte {
	if r.maxBytes <= 0 {
		return attachContext(line, r.hook, r.note)
	}
	// Shortened until the line fits; a note cut short still says what it
	// is about.
	for n := len(r.note); n > 0; n = n * 3 / 4 {
		out := attachContext(line, r.hook, TruncateBytes(r.note, n))
		if len(out)+1 < r.maxBytes && !bytes.Equal(out, line) {
			return out
		}
		if n < 64 {
			break
		}
	}
	return nil
}
