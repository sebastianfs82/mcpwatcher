// Package watcher runs the providers and reconciles MetaMCP whenever one of
// them reports a change, plus periodically.
package watcher

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sebastianfs82/mcpwatcher/internal/reconciler"
	"github.com/sebastianfs82/mcpwatcher/internal/spec"
)

// Provider is a source of server definitions.
type Provider interface {
	// Load returns all servers of the source. An error means the source could
	// not be read completely.
	Load(ctx context.Context) ([]spec.Server, error)
	// Watch calls trigger on every change until ctx ends.
	Watch(ctx context.Context, trigger func(reason string))
}

// Reconciler is the subset of *reconciler.Reconciler the watcher uses.
type Reconciler interface {
	Reconcile(ctx context.Context, d reconciler.Desired) (*reconciler.Result, error)
}

// Status is the outcome of the last reconciliation, for the health endpoint.
type Status struct {
	LastRun   time.Time `json:"last_run"`
	LastError string    `json:"last_error,omitempty"`
	Problems  []string  `json:"problems,omitempty"`
	Sources   []string  `json:"failed_sources,omitempty"`
}

// Watcher serializes all reconciliations in one goroutine.
type Watcher struct {
	providers map[string]Provider // by source
	rec       Reconciler
	logger    *slog.Logger
	interval  time.Duration
	debounce  time.Duration
	watch     map[string]bool // which providers to watch

	trigger chan string

	mu     sync.Mutex
	status Status
}

// New creates a watcher. watch selects the providers whose Watch is started.
func New(providers map[string]Provider, watch map[string]bool, rec Reconciler, interval, debounce time.Duration, logger *slog.Logger) *Watcher {
	return &Watcher{
		providers: providers,
		watch:     watch,
		rec:       rec,
		logger:    logger,
		interval:  interval,
		debounce:  debounce,
		trigger:   make(chan string, 1),
	}
}

// Trigger requests a reconciliation; requests that arrive while one is
// pending are merged.
func (w *Watcher) Trigger(reason string) {
	select {
	case w.trigger <- reason:
	default:
	}
}

// Status returns the outcome of the last reconciliation.
func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

// Run reconciles once, then on every trigger, until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	for source, p := range w.providers {
		if w.watch[source] {
			go p.Watch(ctx, w.Trigger)
		}
	}

	var tick <-chan time.Time
	if w.interval > 0 {
		t := time.NewTicker(w.interval)
		defer t.Stop()
		tick = t.C
	}
	// retry is armed after a failed run so that an unreachable MetaMCP is
	// retried sooner than the next interval.
	var retry <-chan time.Time

	reason := "startup"
	for {
		if ok := w.runOnce(ctx, reason); ok {
			retry = nil
		} else {
			retry = time.After(30 * time.Second)
		}

		select {
		case <-ctx.Done():
			return
		case <-tick:
			reason = "periodic"
		case <-retry:
			reason = "retry"
		case reason = <-w.trigger:
			// Collect the burst of events a compose up/down produces.
			timer := time.NewTimer(w.debounce)
		collect:
			for {
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-w.trigger:
				case <-timer.C:
					break collect
				}
			}
		}
	}
}

func (w *Watcher) runOnce(ctx context.Context, reason string) bool {
	w.logger.Debug("reconciling", "reason", reason)
	d := reconciler.Desired{Complete: map[string]bool{}}
	var failed []string
	for source, p := range w.providers {
		servers, err := p.Load(ctx)
		if err != nil {
			w.logger.Error("could not read source, its servers are left unchanged", "source", source, "error", err)
			failed = append(failed, source)
			continue
		}
		d.Complete[source] = true
		d.Servers = append(d.Servers, servers...)
	}

	res, err := w.rec.Reconcile(ctx, d)

	st := Status{LastRun: time.Now(), Sources: failed}
	if res != nil {
		st.Problems = res.Problems
	}
	if err != nil {
		st.LastError = err.Error()
		w.logger.Error("reconciliation failed", "reason", reason, "error", err)
	} else {
		level := slog.LevelDebug
		if res.Changes > 0 || len(res.Problems) > 0 {
			level = slog.LevelInfo
		}
		w.logger.Log(ctx, level, "reconciliation done", "reason", reason,
			"servers", len(d.Servers), "changes", res.Changes, "problems", len(res.Problems))
	}
	w.mu.Lock()
	w.status = st
	w.mu.Unlock()
	return err == nil && len(failed) == 0
}
