package logstream

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestFollowLiveThenFinish(t *testing.T) {
	pollInterval = 5 * time.Millisecond
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var done atomic.Bool

	got := make(chan []string, 1)
	go func() {
		var lines []string
		err := s.Follow(context.Background(), "dpl_1", done.Load, func(l string) error {
			lines = append(lines, l)
			return nil
		})
		if err != nil {
			t.Error(err)
		}
		got <- lines
	}()

	time.Sleep(20 * time.Millisecond) // follower waits for the file to appear
	w, err := s.Create("dpl_1")
	if err != nil {
		t.Fatal(err)
	}
	w.Printf("building %s", "app")
	fmt.Fprint(w, "step 1\nstep ")
	time.Sleep(20 * time.Millisecond)
	fmt.Fprint(w, "2\nno newline at end")
	w.Close()
	done.Store(true)

	select {
	case lines := <-got:
		want := []string{"==> building app", "step 1", "step 2", "no newline at end"}
		if fmt.Sprint(lines) != fmt.Sprint(want) {
			t.Fatalf("lines = %q, want %q", lines, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Follow did not return after finish")
	}
}

func TestDoneMarker(t *testing.T) {
	s, _ := New(t.TempDir())
	w, _ := s.Create("dpl_1")
	if s.Done("dpl_1") || !s.Exists("dpl_1") {
		t.Fatal("log marked done while still open")
	}
	w.Close()
	if !s.Done("dpl_1") {
		t.Fatal("log not marked done after Close")
	}
	w, _ = s.Create("dpl_1") // reopened, e.g. to note an interruption
	if s.Done("dpl_1") {
		t.Fatal("reopened log still marked done")
	}
	w.Close()
}

func TestFollowFinishedWithoutLog(t *testing.T) {
	s, _ := New(t.TempDir())
	err := s.Follow(context.Background(), "dpl_none", func() bool { return true }, func(string) error {
		t.Fatal("unexpected line")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFollowCancelled(t *testing.T) {
	pollInterval = 5 * time.Millisecond
	s, _ := New(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := s.Follow(ctx, "dpl_x", func() bool { return false }, func(string) error { return nil })
	if err == nil {
		t.Fatal("expected context error")
	}
}

func TestPathCannotEscapeDir(t *testing.T) {
	s := &Store{dir: "/var/lib/parcel/logs"}
	if p := s.Path("../../etc/passwd"); p != "/var/lib/parcel/logs/passwd.log" {
		t.Fatalf("Path escaped: %s", p)
	}
}
