package watcher

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sebastianfs82/mcpwatcher/internal/reconciler"
	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

type stubProvider struct {
	servers []spec.Server
	err     error
}

func (p stubProvider) Load(context.Context) ([]spec.Server, error) { return p.servers, p.err }
func (p stubProvider) Watch(ctx context.Context, _ func(string))   { <-ctx.Done() }

type recordingReconciler struct {
	mu    sync.Mutex
	calls []reconciler.Desired
}

func (r *recordingReconciler) Reconcile(_ context.Context, d reconciler.Desired) (*reconciler.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, d)
	return &reconciler.Result{}, nil
}

func (r *recordingReconciler) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func TestFailedSourceIsMarkedIncomplete(t *testing.T) {
	rec := &recordingReconciler{}
	w := New(map[string]Provider{
		spec.SourceDocker: stubProvider{err: errors.New("daemon down")},
		spec.SourceFile:   stubProvider{servers: []spec.Server{{Name: "a"}}},
	}, nil, rec, 0, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if ok := w.runOnce(context.Background(), "test"); ok {
		t.Error("runOnce must report the failed source")
	}
	d := rec.calls[0]
	if d.Complete[spec.SourceDocker] || !d.Complete[spec.SourceFile] || len(d.Servers) != 1 {
		t.Errorf("desired = %+v", d)
	}
	if st := w.Status(); len(st.Sources) != 1 || st.Sources[0] != spec.SourceDocker {
		t.Errorf("status = %+v", st)
	}
}

func TestTriggersAreDebounced(t *testing.T) {
	rec := &recordingReconciler{}
	w := New(map[string]Provider{spec.SourceFile: stubProvider{}}, nil, rec, 0, 50*time.Millisecond,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	deadline := time.Now().Add(time.Second)
	for rec.count() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for range 10 {
		w.Trigger("burst")
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if got := rec.count(); got != 2 {
		t.Errorf("reconciliations = %d, want 2 (startup + one debounced burst)", got)
	}
}
