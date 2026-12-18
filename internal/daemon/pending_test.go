package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mirlum/scout/internal/config"
	"github.com/mirlum/scout/internal/harness/manifest"
	"github.com/mirlum/scout/internal/harness/parse"
	"github.com/mirlum/scout/internal/redact"
	"github.com/mirlum/scout/internal/watcher"
)

// daemonConRoot builds a daemon with a single claude-code pipeline over
// root (the same shape as the resident daemon, without the store).
func daemonConRoot(t *testing.T, root string) *Daemon {
	t.Helper()
	embedded, _, err := manifest.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := embedded["claude-code"]
	if !ok {
		t.Fatal("claude-code manifest missing")
	}
	key, err := redact.LoadOrCreate(filepath.Join(t.TempDir(), "hash.key"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := parse.NewJSONLScan(*m, parse.Thresholds{})
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.New(m.Allow, m.Hash, key)
	if err != nil {
		t.Fatal(err)
	}
	hp := &harnessPipeline{man: m, redactor: redactor, jsonl: scan, roots: []string{root}, installed: true}
	cfg := config.Defaults()
	return &Daemon{cfg: cfg, pipelines: []*harnessPipeline{hp}}
}

// TestWatcherEventsAreCoalescedPerTarget (§9.4 budget, event path):
//
// The watcher reports the FILE that changed, so a burst of events over the
// same target must NOT trigger one scan per event: the pending jobs are
// coalesced per target and the sources are ACCUMULATED, so the debounce
// window scans every reported source ONCE.
//
// The test pins:
//  1. two events of the SAME target produce ONE pending job (the mutation
//     "one job per event" fails here);
//  2. the job holds BOTH reported sources (the mutation "replace the
//     sources" loses one of them);
//  3. the debounce timer is armed by the FIRST event (the mutation "never
//     arm the timer" leaves the scans pending forever).
func TestWatcherEventsAreCoalescedPerTarget(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	if d.debounceTime == nil {
		t.Fatal("the first event did not arm the debounce timer")
	}
	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "b.jsonl"})

	d.pendMu.Lock()
	jobs := d.pend
	timer := d.debounceTime
	d.pendMu.Unlock()
	if timer != nil {
		timer.Stop() // the flush needs a store: this test only checks the coalescing
	}

	if len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want 1 (the events of a target are coalesced)", len(jobs))
	}
	for _, j := range jobs {
		if j.whole {
			t.Fatal("the pending job scans the WHOLE target: the event path scans only the reported sources")
		}
		if len(j.files) != 2 {
			t.Fatalf("pending job sources = %v, want the 2 reported ones", j.files)
		}
		for _, want := range []string{"a.jsonl", "b.jsonl"} {
			if _, ok := j.files[want]; !ok {
				t.Fatalf("pending job sources = %v, missing %q", j.files, want)
			}
		}
	}
}

// TestWholeTargetEventWinsOverReportedSources (§9.4 budget, event path):
//
// An event about the DIRECTORY itself (a new or removed dir) means the
// whole target must be scanned: nobody reported the sources inside it yet.
// The coalescing keeps that flag: the mutation "the last event wins"
// would narrow the scan to the reported file and miss the new sources.
func TestWholeTargetEventWinsOverReportedSources(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto"}) // the dir itself

	d.pendMu.Lock()
	jobs := d.pend
	timer := d.debounceTime
	d.pendMu.Unlock()
	if timer != nil {
		timer.Stop()
	}

	if len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want 1", len(jobs))
	}
	for _, j := range jobs {
		if !j.whole {
			t.Fatalf("the pending job does not scan the whole target: %+v", j)
		}
		if j.files != nil {
			t.Fatalf("the pending job keeps the per-file list of a whole-target scan: %v", j.files)
		}
	}
}

// TestFlushResetsThePendingJobs (§9.4 budget, event path):
//
// The flush takes the pending jobs, empties the map and disarms the timer:
// the NEXT event arms a new timer. Without the reset the pending map would
// grow forever (a leak under a storm) and the jobs would be scanned twice.
func TestFlushResetsThePendingJobs(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	d.flushPending(ctx)

	d.pendMu.Lock()
	n := len(d.pend)
	timer := d.debounceTime
	d.pendMu.Unlock()
	if n != 0 {
		t.Fatalf("pending jobs after the flush = %d, want 0", n)
	}
	if timer != nil {
		t.Fatal("the debounce timer is still armed after the flush")
	}

	// The next event arms a NEW timer (the daemon does not lose the events
	// that arrive after a flush).
	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "b.jsonl"})
	d.pendMu.Lock()
	timer = d.debounceTime
	jobs := d.pend
	d.pendMu.Unlock()
	if timer == nil {
		t.Fatal("the event after the flush did not arm a new debounce timer")
	}
	timer.Stop()
	if len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want 1", len(jobs))
	}
}
