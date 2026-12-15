// Package logstream stores build logs as one file per deployment and lets
// readers follow them live, the same way whether the build is running in
// this process or finished before a restart.
package logstream

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// pollInterval is how often followers check for new output.
var pollInterval = 150 * time.Millisecond

// Store manages log files under a directory.
type Store struct {
	dir string
}

// New returns a Store rooted at dir, creating it if needed.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Path returns the log file for a deployment.
func (s *Store) Path(id string) string {
	return filepath.Join(s.dir, filepath.Base(id)+".log")
}

// donePath marks a log as complete: its writer was closed, so nothing
// more will be appended.
func (s *Store) donePath(id string) string { return s.Path(id) + ".done" }

// Done reports whether the deployment's log is complete.
func (s *Store) Done(id string) bool {
	_, err := os.Stat(s.donePath(id))
	return err == nil
}

// Exists reports whether a log was ever started for the deployment.
func (s *Store) Exists(id string) bool {
	_, err := os.Stat(s.Path(id))
	return err == nil
}

// Writer appends to a deployment's log. It is safe for concurrent use, so
// a build's stdout and stderr can share it.
type Writer struct {
	mu   sync.Mutex
	f    *os.File
	done string
}

// Create opens a deployment's log for appending.
func (s *Store) Create(id string) (*Writer, error) {
	// Reopening (e.g. to note an interrupted build) un-completes the log.
	_ = os.Remove(s.donePath(id))
	f, err := os.OpenFile(s.Path(id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	return &Writer{f: f, done: s.donePath(id)}, nil
}

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.Write(p)
}

// Printf writes a formatted line, prefixed so Parcel's own messages stand
// out from build tool output.
func (w *Writer) Printf(format string, args ...any) {
	fmt.Fprintf(w, "==> "+format+"\n", args...)
}

// Close closes the file and marks the log complete.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	err := w.f.Close()
	if merr := os.WriteFile(w.done, nil, 0o640); err == nil {
		err = merr
	}
	return err
}

// Follow calls fn for each complete line of a deployment's log, waiting
// for new lines until finished reports true and the file is drained, or
// ctx is cancelled. A trailing partial line is delivered at the end.
func (s *Store) Follow(ctx context.Context, id string, finished func() bool, fn func(line string) error) error {
	path := s.Path(id)
	var f *os.File
	for {
		var err error
		f, err = os.Open(path)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if finished() {
			return nil // finished without ever producing a log
		}
		if err := sleep(ctx); err != nil {
			return err
		}
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64<<10)
	var partial strings.Builder
	for {
		// Decide whether this is the final pass before reading, so lines
		// written just before the build finished are never missed.
		done := finished()
		for {
			chunk, err := r.ReadString('\n')
			partial.WriteString(chunk)
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			line := strings.TrimRight(partial.String(), "\r\n")
			partial.Reset()
			if err := fn(line); err != nil {
				return err
			}
		}
		if done {
			if partial.Len() > 0 {
				return fn(partial.String())
			}
			return nil
		}
		if err := sleep(ctx); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context) error {
	t := time.NewTimer(pollInterval)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
