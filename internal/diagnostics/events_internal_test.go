package diagnostics

import (
	"encoding/json/v2"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

type fixedTime struct{ clock.Real }

func (fixedTime) Now() time.Time { return instant }

func journal(t *testing.T) Journal {
	t.Helper()
	return Journal{Dir: filepath.Join(t.TempDir(), "observations"), Server: sourceID}
}

func TestScanFailureToPrivateBundle(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	j := journal(t)
	handler := NewRecorder(fixedTime{})
	log := slog.New(handler)
	stop := j.Start(handler)
	const rid = "12ab34cd56ef-0-sources"
	ctx := application.WithRequestID(t.Context(), rid)
	log.With(slog.String("path", canary)).DebugContext(ctx, "finished a source run", slog.String("run", jobID),
		slog.String("connection", sourceID),
		slog.String("trigger", canary), slog.String("state", "failed"), slog.String("coverage", "blocked"),
		slog.String("failure", "access_denied"), slog.String("message", canary))
	log.ErrorContext(ctx, canary, slog.String("request_id", "abababababab-99"), slog.String("error", canary),
		slog.String("run", canary), slog.Int("rpc_code", -1))
	log.WarnContext(ctx, canary, slog.String("failure", canary), slog.String("state", canary),
		slog.String("connection", canary), slog.String("request_id", canary))
	log.WithGroup(canary).ErrorContext(ctx, canary)
	log.InfoContext(ctx, canary)
	log.InfoContext(ctx, "made the daily backup, which a restore check passed", slog.String("path", canary))
	log.ErrorContext(ctx, "the daily backup failed", slog.String("error", canary))
	stop()
	h := j.Load(instant)
	c.Assert(h.Events, qt.HasLen, 5)
	c.Assert(h.Events[0], qt.Equals, Event{
		Kind: "scan", At: instant, Request: rid, Job: jobID, Source: sourceID,
		State: "failed", Coverage: "blocked", Failure: "access_denied",
	})
	c.Assert(h.Events[1], qt.Equals, Event{Kind: "error", Request: "abababababab-99", At: instant, Code: -1})
	c.Assert(h.Events[2], qt.Equals, Event{Kind: "warning", At: instant, State: "unknown", Failure: "unknown"})
	c.Assert(h.Daily.Failed, qt.IsTrue)
	c.Assert(h.Daily.Verified, qt.Equals, instant)
	c.Assert(h.Incomplete, qt.IsFalse)
	contents, err := privfile.Read(filepath.Join(j.Dir, eventFile), maxBytes)
	c.Assert(err, qt.IsNil)
	c.Assert(string(contents), qt.Not(qt.Contains), canary)
	c.Assert(j.Load(instant.Add(retention-time.Nanosecond)).Events, qt.HasLen, 5)
	c.Assert(j.Load(instant.Add(retention)).Events, qt.HasLen, 0)
	c.Assert(j.Load(instant.Add(-time.Nanosecond)).Events, qt.HasLen, 0)
}

func TestBoundedRecorderAndTamperedJournal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	j := journal(t)
	h := &Recorder{queue: make(chan Event, maxRows), clock: fixedTime{}}
	log := slog.New(h)
	for i := range maxRows + 7 {
		log.Warn(canary, slog.Int("rpc_code", i))
	}
	var history History
	h.flush(j, &history)
	c.Assert(history.Events, qt.HasLen, maxRows)
	c.Assert(history.Dropped, qt.Equals, uint64(7))
	log.Warn("a source run was fenced before it finished", slog.String("run", jobID))
	h.flush(j, &history)
	got := j.Load(instant)
	c.Assert(got.Events, qt.HasLen, maxRows)
	c.Assert(got.Events[0].Code, qt.Equals, int64(1))
	c.Assert(got.Events[maxRows-1].Kind, qt.Equals, "fenced")

	raw := Event{At: instant, Job: canary, Request: canary, Source: canary, State: canary, Coverage: canary, Kind: canary, Failure: canary}
	c.Assert(save(j, eventFile, History{Events: []Event{raw}}), qt.IsNil)
	data, err := json.Marshal(j.Load(instant))
	c.Assert(err, qt.IsNil)
	c.Assert(string(data), qt.Not(qt.Contains), canary)
	c.Assert(save(j, eventFile, strings.Repeat("x", maxBytes)), qt.ErrorIs, privfile.ErrTooLarge)
	c.Assert(os.WriteFile(filepath.Join(j.Dir, eventFile), []byte(canary), 0o600), qt.IsNil)
	c.Assert(j.Load(instant).Incomplete, qt.IsTrue)
	bad := Journal{Dir: "relative"}
	h.flush(bad, &history)
	c.Assert(history.Incomplete, qt.IsTrue)
}

func TestBackupAndRestoreStatusSurviveFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	j := journal(t)
	c.Assert(j.Backup(t.Context(), instant, nil), qt.IsNil)
	c.Assert(j.Restore(t.Context(), instant, os.ErrPermission), qt.IsNil)
	next := instant.Add(time.Hour)
	c.Assert(j.Backup(t.Context(), next, os.ErrExist), qt.IsNil)
	h := j.Load(next)
	c.Assert(h.Backup, qt.Equals, Recovery{Attempt: next, Verified: instant, Failed: true})
	c.Assert(h.Restore, qt.Equals, Recovery{Attempt: instant, Failed: true})
	c.Assert(j.Restore(t.Context(), next, nil), qt.IsNil)
	c.Assert(j.Load(next).Restore, qt.Equals, Recovery{Attempt: next, Verified: next})
	j.Server = jobID
	h = j.Load(next)
	c.Assert(h.Backup, qt.Equals, Recovery{})
	c.Assert(h.Restore, qt.Equals, Recovery{})
	c.Assert(h.Incomplete, qt.IsTrue)
}

func TestFullQueueStillRetainsLastDailyResult(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := NewRecorder(fixedTime{})
	log := slog.New(h)
	for range maxRows {
		log.Warn(canary)
	}
	log.Info("made the daily backup, which a restore check passed")
	log.Error("the daily backup failed")
	j := journal(t)
	var history History
	h.flush(j, &history)
	got := j.Load(instant)
	c.Assert(got.Events, qt.HasLen, maxRows)
	c.Assert(got.Dropped, qt.Equals, uint64(2))
	c.Assert(got.Daily, qt.Equals, Recovery{Attempt: instant, Verified: instant, Failed: true})
	c.Assert(h.retry, qt.IsFalse)
}

func TestOutOfOrderRecoveryObservations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	j := journal(t)
	results := make(chan error, 8)
	for i := range cap(results) {
		go func() {
			var outcome error
			if i%2 != 0 {
				outcome = os.ErrExist
			}
			results <- j.Backup(t.Context(), instant.Add(time.Duration(i)*time.Minute), outcome)
		}()
	}
	for range cap(results) {
		c.Assert(<-results, qt.IsNil)
	}
	c.Assert(j.Backup(t.Context(), instant, nil), qt.IsNil)
	got := j.Load(instant.Add(time.Hour))
	c.Assert(got.Backup, qt.Equals, Recovery{Attempt: instant.Add(7 * time.Minute), Verified: instant.Add(6 * time.Minute), Failed: true})
	c.Assert(Journal{}.Restore(t.Context(), instant, nil), qt.ErrorIs, privfile.ErrInsecure)
}

func TestSchedulerReasonCodes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, code := range []string{"no_adapter", "source_moved", "refused"} {
		f := synthetic()
		f.runs.Runs[0].Failure = code
		report, err := Collect(t.Context(), f, instant)
		c.Assert(err, qt.IsNil)
		c.Assert(report.Sources[0].Latest.Failure, qt.Equals, code)
		e := Event{Failure: code}
		c.Assert(e.cleaned().Failure, qt.Equals, code)
	}
}
