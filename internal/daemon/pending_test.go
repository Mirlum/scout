package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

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
//
// The quiet window is simulated here (the pending event is made old): this
// test pins the reset of the flush itself, not the quiet window (that one
// has its own tests below).
func TestFlushResetsThePendingJobs(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(200 * time.Millisecond)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	// The activity paused: the flush takes the pending jobs.
	d.pendMu.Lock()
	d.pendLast = time.Now().Add(-time.Hour)
	d.pendMu.Unlock()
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

// TestTheQuietWindowDefersTheScan (§9.4 budget, event path):
//
// The scan happens when the filesystem activity PAUSES (P4, the quiet
// window), NOT when the first event arrives. A flush that runs while the
// activity continues does NOT take the pending jobs: they stay pending and
// the timer is re-armed for the rest of the window.
//
// WHY (§9.4): under an event storm the same source is reported over and
// over. With a leading window the daemon re-opens it on EVERY report, and
// on Windows opening a file that was just written costs ~8 ms (the
// antivirus scan of the fresh write: measured on windows/amd64). With the
// quiet window the source is read ONCE per burst.
//
// The mutation "the flush takes the jobs whatever the activity does" fails
// here (it is the regression this test exists for).
func TestTheQuietWindowDefersTheScan(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(200 * time.Millisecond)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	// The activity does NOT pause: the flush must defer the scan.
	d.flushPending(ctx)

	d.pendMu.Lock()
	jobs := d.pend
	timer := d.debounceTime
	d.pendMu.Unlock()
	if len(jobs) != 1 {
		t.Fatalf("pending jobs after the flush = %d, want 1 (the quiet window defers the scan)", len(jobs))
	}
	for _, j := range jobs {
		if len(j.files) != 1 {
			t.Fatalf("deferred sources = %v, want the reported one", j.files)
		}
	}
	if timer == nil {
		t.Fatal("the flush did not re-arm the timer for the rest of the quiet window")
	}
	timer.Stop()
}

// TestTheScanHappensWhenTheActivityPauses (§9.4 budget, event path):
//
// The counterpart of the test above: when the activity pauses (the newest
// event is older than the quiet window), the flush takes the pending jobs
// and leaves the pending map empty (no leak, no double scan). The mutation
// "the quiet window defers everything" fails here.
func TestTheScanHappensWhenTheActivityPauses(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(200 * time.Millisecond)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	// The activity paused: the pending jobs are older than the window.
	d.pendMu.Lock()
	d.pendLast = time.Now().Add(-time.Hour)
	d.pendMu.Unlock()

	d.flushPending(ctx)

	d.pendMu.Lock()
	n := len(d.pend)
	timer := d.debounceTime
	d.pendMu.Unlock()
	if n != 0 {
		t.Fatalf("pending jobs after the flush = %d, want 0 (the paused activity was scanned)", n)
	}
	if timer != nil {
		t.Fatal("the debounce timer is still armed after the flush")
	}
}

// TestTheDeferredSourcesAreScannedWhenTheActivityPauses (§9.4 budget,
// event path):
//
// The deferral must not LOSE the sources: once the activity pauses, the
// next flush scans them all. The mutation "the deferred sources are
// dropped" fails here.
func TestTheDeferredSourcesAreScannedWhenTheActivityPauses(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(200 * time.Millisecond)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	d.flushPending(ctx) // deferred: the activity has not paused

	// The activity pauses: the next flush takes the source.
	d.pendMu.Lock()
	d.pendLast = time.Now().Add(-time.Hour)
	d.pendMu.Unlock()
	d.flushPending(ctx)

	d.pendMu.Lock()
	n := len(d.pend)
	d.pendMu.Unlock()
	if n != 0 {
		t.Fatalf("pending jobs after the second flush = %d, want 0 (the source was scanned)", n)
	}
}

// TestTheSourcesOfAStormAreScannedOnce (§9.4 budget, event path):
//
// A storm reports the SAME source over and over. The quiet window keeps
// ONE pending job per target with the union of the reported sources: the
// daemon reads each source ONCE per burst (not once per report).
//
// The mutation "the pending job replaces the previous source list" fails
// here (the sources of the burst would be lost).
func TestTheSourcesOfAStormAreScannedOnce(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(200 * time.Millisecond)
	ctx := context.Background()

	for _, f := range []string{"a.jsonl", "b.jsonl", "a.jsonl"} {
		d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: f})
	}

	d.pendMu.Lock()
	jobs := d.pend
	timer := d.debounceTime
	d.pendMu.Unlock()
	if len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want 1 (the storm is coalesced per target)", len(jobs))
	}
	for _, j := range jobs {
		if len(j.files) != 2 {
			t.Fatalf("pending sources = %v, want the two distinct ones", j.files)
		}
	}
	if timer != nil {
		timer.Stop()
	}
}

// TestTheMaxWaitForcesTheScan (§9.4 budget, event path):
//
// The quiet window alone starves the event path under SUSTAINED activity:
// the sources pile up until the activity pauses. The MAX-WAIT bounds that
// wait: when the OLDEST pending source has waited longer than the bound, the
// scan happens EVEN IF the activity continues.
//
// The mutation "the flush only waits for the quiet window" fails here (the
// event path would never scan during a storm that lasts minutes).
func TestTheMaxWaitForcesTheScan(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(time.Hour) // the quiet window never closes
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})
	// The storm continues: the newest event is NOW (the quiet window is
	// wide open) but the oldest pending source has waited too long.
	d.pendMu.Lock()
	d.pendFirst = time.Now().Add(-time.Hour)
	d.pendLast = time.Now()
	d.pendMu.Unlock()

	d.flushPending(ctx)

	d.pendMu.Lock()
	n := len(d.pend)
	timer := d.debounceTime
	d.pendMu.Unlock()
	if n != 0 {
		t.Fatalf("pending jobs after the flush = %d, want 0 (the max-wait forced the scan)", n)
	}
	if timer != nil {
		t.Fatal("the debounce timer is still armed after the flush")
	}
}

// TestTheMaxWaitBoundsTheDelay (§9.4 budget, event path):
//
// The timer of the event path fires at the FIRST of the two deadlines (the
// quiet window OR the max-wait). With a quiet window of one hour and a
// max-wait of 100 ms, the scan happens in ~100 ms — NOT in one hour.
//
// The mutation "the timer is armed for the quiet window only" fails here
// (the scan would be an hour late).
func TestTheMaxWaitBoundsTheDelay(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(time.Hour)
	d.maxWait = 100 * time.Millisecond
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})

	deadline := time.Now().Add(5 * time.Second)
	for {
		d.pendMu.Lock()
		n := len(d.pend)
		d.pendMu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pending sources were not scanned within the max-wait (pending=%d)", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTheDebounceDisabledScansEveryEvent (§9.4 budget, event path):
//
// The config documents "debounce = 0 → one scan per event". The mutation
// "the debounce=0 case never scans" fails here (the events would pile up
// forever).
func TestTheDebounceDisabledScansEveryEvent(t *testing.T) {
	root := t.TempDir()
	slug := filepath.Join(root, "proyecto")
	if err := os.MkdirAll(slug, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemonConRoot(t, root)
	d.cfg.Watcher.Debounce = config.Duration(0)
	ctx := context.Background()

	d.onWatcherEvent(ctx, watcher.Event{Root: root, Rel: "proyecto", File: "a.jsonl"})

	d.pendMu.Lock()
	n := len(d.pend)
	timer := d.debounceTime
	d.pendMu.Unlock()
	if n != 0 {
		t.Fatalf("pending jobs = %d, want 0 (the debounce is disabled: the event is scanned at once)", n)
	}
	if timer != nil {
		t.Fatal("the debounce timer is armed with the debounce disabled")
	}
}
