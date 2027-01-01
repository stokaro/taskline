package diagnostics

import (
	"context"
	"log/slog"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Event excludes the original message and all unrecognized attributes.
type Event struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Request  string    `json:"request_id,omitzero"`
	Job      string    `json:"job_id,omitzero"`
	Source   string    `json:"source_id,omitzero"`
	Code     int64     `json:"rpc_code,omitzero"`
	State    string    `json:"state,omitzero"`
	Coverage string    `json:"coverage,omitzero"`
	Failure  string    `json:"failure,omitzero"`
}

const (
	dailyOK     = "daily_backup"
	dailyFailed = "daily_failure"
)

var request = regexp.MustCompile(`^[0-9a-f]{12}-\d{1,20}(-sources|\.\d{1,20})?$`)

func (e *Event) cleaned() Event {
	if !request.MatchString(e.Request) {
		e.Request = ""
	}
	e.Kind = label(e.Kind, "scan", "fenced", dailyOK, dailyFailed, "warning", "error")
	e.Job = safeID(e.Job)
	e.Source = safeID(e.Source)
	e.State = label(e.State, ipc.RunState("").Enum()...)
	e.Coverage = label(e.Coverage, ipc.Coverage("").Enum()...)
	e.Failure = failure(e.Failure)
	return *e
}

func (e *Event) collect(a slog.Attr) bool {
	if a.Key == "rpc_code" && a.Value.Kind() == slog.KindInt64 {
		e.Code = a.Value.Int64()
	}
	if a.Value.Kind() != slog.KindString {
		return true
	}
	switch a.Key {
	case "request_id":
		e.Request = a.Value.String()
	case "run":
		e.Job = a.Value.String()
	case "connection":
		e.Source = a.Value.String()
	case "state":
		e.State = a.Value.String()
	case "coverage":
		e.Coverage = a.Value.String()
	case "failure":
		e.Failure = a.Value.String()
	}
	return true
}

// Recorder accepts only explicitly recognized operational fields. It never waits for disk in a command or scheduler callback.
type Recorder struct {
	clock   clock.Clock
	queue   chan Event
	dropped atomic.Uint64
	mu      sync.Mutex
	daily   Recovery
	retry   bool
}

// NewRecorder buffers startup events until the core acquires the writer lock.
func NewRecorder(clk clock.Clock) *Recorder {
	return &Recorder{clock: clk, queue: make(chan Event, maxRows)}
}

// Start is called once while holding the workspace lock. A rejected second
// process must never overwrite the first writer's observations.
func (j Journal) Start(h *Recorder) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); h.run(j, stop) }()
	return func() { close(stop); <-done }
}

// Enabled includes debug-level completions of successful scans.
func (*Recorder) Enabled(context.Context, slog.Level) bool { return true }

// WithAttrs drops all inherited attributes.
func (h *Recorder) WithAttrs([]slog.Attr) slog.Handler { return h }

// WithGroup discards groups, which have no approved schema.
func (*Recorder) WithGroup(string) slog.Handler { return slog.DiscardHandler }

// Handle projects an event or immediately discards it.
func (h *Recorder) Handle(ctx context.Context, r slog.Record) error {
	e := Event{At: h.clock.Now().UTC(), Request: application.RequestID(ctx)}
	switch r.Message {
	case "finished a source run":
		e.Kind = "scan"
	case "a source run was fenced before it finished":
		e.Kind = "fenced"
	case "made the daily backup, which a restore check passed":
		e.Kind = dailyOK
	case "the daily backup failed":
		e.Kind = dailyFailed
	default:
		if r.Level < slog.LevelWarn {
			return nil
		}
		e.Kind = "warning"
		if r.Level >= slog.LevelError {
			e.Kind = "error"
		}
	}
	if e.Kind == dailyOK || e.Kind == dailyFailed {
		h.mu.Lock()
		h.daily.merge(Recovery{Attempt: e.At, Failed: e.Kind == dailyFailed})
		h.mu.Unlock()
	}
	r.Attrs(e.collect)
	select {
	case h.queue <- e.cleaned():
	default:
		h.dropped.Add(1)
	}
	return nil
}

func (h *Recorder) run(j Journal, stop <-chan struct{}) {
	history, ok := read[History](j, eventFile)
	history.Incomplete = history.Incomplete || !ok
	history.Backup, history.Restore = Recovery{}, Recovery{}
	h.flush(j, &history)
	for {
		timer := h.clock.NewTimer(5 * time.Second)
		select {
		case <-timer.C():
			if h.retry || h.dropped.Load() > 0 || len(h.queue) > 0 ||
				len(history.Events) > 0 && !history.Events[0].At.After(h.clock.Now().Add(-retention)) {
				h.flush(j, &history)
			}
		case <-stop:
			timer.Stop()
			h.flush(j, &history)
			return
		}
	}
}

func (h *Recorder) flush(j Journal, history *History) {
	history.Dropped += h.dropped.Swap(0)
	for range len(h.queue) {
		e := <-h.queue
		history.Events = append(history.Events, e)
	}
	h.mu.Lock()
	daily := h.daily
	h.mu.Unlock()
	history.Daily.merge(daily)
	history.prune(h.clock.Now())
	h.retry = save(j, eventFile, *history) != nil
	if h.retry {
		history.Incomplete = true
	}
}
