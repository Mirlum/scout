package watcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// TestHandlerReceivesEventsInline (§9.4 budget, event path):
//
// The daemon does NOT read the Events() channel anymore: the watcher calls
// the handler INLINE, in its own goroutine. The channel handoff woke an OS
// thread per event and was the dominant CPU item of the daemon under an
// event storm.
//
// The test pins:
//  1. the handler receives the event (the mutation "ignore the handler"
//     fails here);
//  2. the handler runs INLINE: onFSEvent returns only AFTER the handler
//     ran (the mutation "deliver the event in a goroutine" fails here);
//  3. with a handler registered the Events() channel stays EMPTY: the two
//     delivery paths are exclusive (the mutation "deliver twice" fails
//     here).
func TestHandlerReceivesEventsInline(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The synthetic event names a file that does NOT exist: no real FS
	// event can carry that name, so the assertions see only the synthetic
	// one (the setup of the fixture produces real events of its own).
	const ghost = "ghost.jsonl"
	ghostPath := filepath.Join(slug, ghost)

	var got []Event
	// The handler is registered BEFORE the watcher starts: the daemon does
	// the same (§9.4).
	w.SetHandler(func(ev Event) {
		if ev.File == ghost {
			got = append(got, ev)
		}
	})
	w.Start(ctx)
	w.Reconcile(time.Now())

	w.onFSEvent(fsnotify.Event{Name: ghostPath, Op: fsnotify.Write})

	// (2) INLINE: the handler already ran when onFSEvent returned.
	if len(got) != 1 {
		t.Fatalf("handler called %d times, want 1 (the event is delivered inline)", len(got))
	}
	if got[0].Kind != OpWrite {
		t.Fatalf("event kind = %v, want OpWrite", got[0].Kind)
	}
	if got[0].File != ghost {
		t.Fatalf("event file = %q, want %q", got[0].File, ghost)
	}

	// (3) The channel path is NOT used when a handler is registered.
	deadline := time.After(500 * time.Millisecond)
	for {
		select {
		case ev := <-w.Events():
			if ev.File == ghost {
				t.Fatalf("the event was ALSO delivered by the channel: %+v", ev)
			}
		case <-deadline:
			return
		}
	}
}

// TestFsnotifyChannelIsBuffered (§9.4 budget, event path):
//
// The fsnotify events channel is BUFFERED (eventBufferSize slots). With the
// default UNBUFFERED channel (inotify/kqueue) every event is a blocking
// handoff between the fsnotify reader goroutine and the watcher loop: one
// thread park/unpark per event, which was the dominant CPU item of the
// daemon under an event storm.
//
// The mutation "create the watcher with fsnotify.NewWatcher()" (unbuffered)
// fails here.
func TestFsnotifyChannelIsBuffered(t *testing.T) {
	root := t.TempDir()
	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if got := cap(w.fsw.Events); got != eventBufferSize {
		t.Fatalf("fsnotify channel capacity = %d, want %d (the channel must be buffered: one wake-up per batch, not per event)",
			got, eventBufferSize)
	}
}

// TestHandlerCanCallBackIntoTheWatcher (§9.4 budget, event path):
//
// The handler is called WITHOUT the watcher lock: the consumer (the daemon)
// calls back into the watcher (hot set, targets) without deadlocking. The
// mutation "call the handler with the lock held" deadlocks here.
func TestHandlerCanCallBackIntoTheWatcher(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	transcript := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Reconcile(time.Now())

	done := make(chan struct{})
	w.SetHandler(func(ev Event) {
		// The daemon reads the hot set while handling the event.
		_ = w.HotSet()
		_ = w.NOFILE()
		close(done)
	})

	w.onFSEvent(fsnotify.Event{Name: transcript, Op: fsnotify.Write})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler deadlocked calling back into the watcher")
	}
}

// TestEventChannelPathStillWorks (§9.4 budget, event path):
//
// The Events() channel is still the delivery path when NO handler is
// registered (the watcher is a library: the channel is its public API). The
// mutation "always deliver to the handler" (or "drop the channel path")
// fails here.
func TestEventChannelPathStillWorks(t *testing.T) {
	root := t.TempDir()
	slug := mkTree(t, root, "proyecto", "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d")
	transcript := filepath.Join(slug, "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl")
	if err := os.WriteFile(transcript, []byte("{\"type\":\"assistant\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := New(Config{HotWindow: time.Minute, ReconcileEnabled: false}, jsonlRoot(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Reconcile(time.Now())

	w.onFSEvent(fsnotify.Event{Name: transcript, Op: fsnotify.Write})
	ev := waitForEvent(t, w, func(e Event) bool { return e.Kind == OpWrite })
	if ev.File != "a1b2c3d4-e5f6-4a1b-8c2d-3e4f5a6b7c8d.jsonl" {
		t.Fatalf("event file = %q, want the transcript name", ev.File)
	}
}
