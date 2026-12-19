package monitor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type scriptWatcher struct {
	mu      sync.Mutex
	batches [][]Event
}

func (w *scriptWatcher) Drain() ([]Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.batches) == 0 {
		return nil, nil
	}
	next := w.batches[0]
	w.batches = w.batches[1:]
	return next, nil
}
func (w *scriptWatcher) push(events ...Event) {
	w.mu.Lock()
	w.batches = append(w.batches, events)
	w.mu.Unlock()
}
func (*scriptWatcher) Refresh(string) error { return nil }
func (*scriptWatcher) Close()               {}
func (*scriptWatcher) Name() string         { return "script" }

func TestHelpersExcludedBeneathAndSafePrefix(t *testing.T) {
	if excluded("") {
		t.Fatal("empty root path must not be excluded")
	}
	if !excluded(".crease/state.db") || !excluded("../outside") {
		t.Fatal("unsafe or metadata path not excluded")
	}
	if excluded("src/main.go") {
		t.Fatal("normal path excluded")
	}
	if !beneath("a/b/c", "") || !beneath("a/b", "a/b") || !beneath("a/b/c", "a/b") {
		t.Fatal("beneath returned false for descendant")
	}
	if beneath("a/bc", "a/b") {
		t.Fatal("beneath matched non-descendant prefix sibling")
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := safePrefix(root, "a/b/file"); err != nil {
		t.Fatalf("safePrefix valid path: %v", err)
	}
	notDir := filepath.Join(root, "regular")
	if err := os.WriteFile(notDir, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := safePrefix(notDir, "child"); err == nil {
		t.Fatal("safePrefix accepted regular file as root")
	}
	if err := safePrefix(root, "regular/child"); err == nil {
		t.Fatal("safePrefix accepted regular file as parent")
	}
	outside := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err == nil {
		if err := safePrefix(root, "link/child"); err == nil {
			t.Fatal("safePrefix followed symlink parent")
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
}

func TestQueryValidationAndDuplicateLockAndDeduplication(t *testing.T) {
	root := t.TempDir()
	meta := filepath.Join(root, ".crease")
	if err := os.MkdirAll(meta, 0700); err != nil {
		t.Fatal(err)
	}

	// Missing endpoint fails.
	if _, err := Query(root, "status", "", 0); err == nil {
		t.Fatal("Query succeeded without endpoint")
	}
	// Non-loopback host or invalid token length fails closed.
	for name, body := range map[string]string{
		"bad_json":     "{not-json",
		"non_loopback": `{"Address":"192.0.2.1:9999","Token":"` + strings.Repeat("a", 64) + `"}`,
		"short_token":  `{"Address":"127.0.0.1:9999","Token":"short"}`,
	} {
		if err := os.WriteFile(endpointFile(root), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Query(root, "status", "", 0); err == nil {
			t.Fatalf("Query accepted %s endpoint", name)
		}
	}
	_ = os.Remove(endpointFile(root))

	w := &scriptWatcher{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, root, func(string) (watcher, error) { return w, nil })
	}()

	deadline := time.Now().Add(5 * time.Second)
	var first Response
	for {
		var err error
		first, err = Query(root, "changes", "", 0)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("monitor startup timed out: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if first.Backend != "script" || !first.Full {
		t.Fatalf("unexpected initial response: %+v", first)
	}

	// Second concurrent monitor on the same workspace must fail on the lock.
	if err := run(ctx, root, func(string) (watcher, error) { return &scriptWatcher{}, nil }); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("expected duplicate monitor lock error, got %v", err)
	}

	// Unsupported operation returns an error.
	if _, err := Query(root, "bogus", first.Epoch, first.Seq); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected unsupported op error, got %v", err)
	}

	// Duplicate events in one drain are deduplicated while preserving order.
	w.push(
		Event{Path: "src/a.go"},
		Event{Path: "src/b.go"},
		Event{Path: "src/a.go"},
	)
	resp, err := Query(root, "changes", first.Epoch, first.Seq)
	if err != nil {
		t.Fatalf("changes query: %v", err)
	}
	if resp.Full || len(resp.Events) != 2 || resp.Events[0].Path != "src/a.go" || resp.Events[1].Path != "src/b.go" {
		t.Fatalf("unexpected deduplicated events: %+v", resp)
	}

	// Future cursor triggers Full rescan.
	future, err := Query(root, "changes", resp.Epoch, resp.Seq+10)
	if err != nil || !future.Full {
		t.Fatalf("future sequence did not force full rescan: %+v %v", future, err)
	}

	if _, err := Query(root, "stop", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
