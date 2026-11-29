package core

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Limits of the check of the binary at the launch path: `version --json`
// must finish within describeTimeout and write at most maxReport bytes;
// up to maxReportErr bytes of its standard error go to the log.
const (
	describeTimeout = 2 * time.Second
	maxReport       = 16 << 10
	maxReportErr    = 1 << 10
)

// ErrHandoff classifies a handoff that the new image of the core refuses
// to complete, and an exec that fails. The process then exits, and the
// next core starts the ordinary way.
var ErrHandoff = errx.NewSentinel("the handoff to the binary at the launch path failed")

// ErrHandingOff reports that a maintenance operation cannot begin, because
// the core has decided to hand off.
var ErrHandingOff = errx.NewSentinel("the core is handing off to the binary at its launch path")

// Handoff configures how [ServeLocal] replaces itself with the binary at
// its launch path when a client drains it (docs/architecture.md §5).
// Without a Path the core refuses every drain; with one, Args, Environ and
// Exec are required.
type Handoff struct {
	// Path is the launch path: the absolute path the running executable
	// was started from, recorded at start.
	Path string
	// Args are the arguments of the new image, args[0] included: the
	// arguments of this process.
	Args []string
	// Environ returns the environment of the new image, which passes it
	// the lock on descriptor fd.
	Environ func(fd int) []string
	// Exec replaces the image of this process; it returns only when that
	// fails ([procexec.Replace]). After an error classified
	// [procexec.ErrNotReplaced] the process is unchanged and the core
	// serves again; after any other error it exits.
	Exec func(path string, args, env []string) error
	// Adopt says that the previous image of this process handed off to
	// this one and kept the lock open on descriptor LockFD.
	Adopt  bool
	LockFD int
}

// Maintenance tracks the maintenance operations of a serving core, such as
// a backup or a restore. A core refuses to hand off while one runs, and
// once it has decided to hand off, none can begin. A migration runs before
// the core serves, so no drain can meet one. The zero value is ready.
type Maintenance struct {
	mu     sync.Mutex
	active int
	closed bool
}

// Begin starts a maintenance operation; end ends it. It fails with
// [ErrHandingOff] once the core has decided to hand off.
func (m *Maintenance) Begin() (end func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errx.Classify(errors.New("no maintenance can begin: the core is handing off to a new build"), ErrHandingOff)
	}
	m.active++
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.active--
	}), nil
}

// close keeps maintenance from beginning, unless one runs; it reports
// whether it closed the gate.
func (m *Maintenance) close() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = m.active == 0
	return m.closed
}

// reopen undoes close.
func (m *Maintenance) reopen() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = false
}

// busy reports whether a maintenance operation runs.
func (m *Maintenance) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active > 0
}

// decider decides the drain requests of a serving core: it honors one only
// when the core is not in maintenance and the binary at the launch path is
// another build that can open the store's schema version. It writes the
// handoff marker when it honors one.
type decider struct {
	handoff Handoff
	layout  runtime.Layout
	buildID string
	schema  int
	maint   *Maintenance
	clock   clock.Clock
	log     *slog.Logger
}

var _ local.Drainer = (*decider)(nil)

// DecideDrain implements [local.Drainer]. A marker write that fails may
// still have left the marker in place, after the rename, so it is
// removed: a marker next to a serving core would make clients wait for a
// handoff that does not happen.
func (d *decider) DecideDrain(ctx context.Context) (local.DrainDecision, error) {
	target, r := d.check(ctx)
	if r == nil && !d.maint.close() {
		r = refuse(ipc.RefusalMaintenance, "a maintenance operation began while the binary was checked")
	}
	if r != nil {
		d.log.LogAttrs(ctx, slog.LevelInfo, "refused a drain",
			application.RequestAttrs(ctx, slog.String("reason", string(r.Reason)), slog.String("message", r.Message))...)
		return local.DrainDecision{Refusal: r}, nil
	}
	err := runtime.WriteMarker(d.layout, runtime.Marker{Target: target, PID: os.Getpid(), Time: d.clock.Now().UTC()})
	if err != nil {
		d.maint.reopen()
		return local.DrainDecision{}, errors.Join(err, runtime.RemoveMarker(d.layout))
	}
	d.log.LogAttrs(ctx, slog.LevelInfo, "draining to hand off",
		application.RequestAttrs(ctx, slog.String("path", d.handoff.Path), slog.String("target", target))...)
	return local.DrainDecision{Target: target}, nil
}

// check returns the build ID of the binary at the launch path, or why the
// core does not hand off to it.
func (d *decider) check(ctx context.Context) (string, *ipc.DrainRefusal) {
	path := d.handoff.Path
	if d.maint.busy() {
		return "", refuse(ipc.RefusalMaintenance, "a maintenance operation is running")
	}
	if path == "" {
		return "", refuse(ipc.RefusalTargetUnusable, "this core does not know its launch path")
	}
	id, err := buildinfo.IDOf(path)
	if err != nil {
		return "", refuse(ipc.RefusalTargetUnusable, "the binary at "+path+" cannot be read: "+err.Error())
	}
	if id == d.buildID {
		return "", refuse(ipc.RefusalUnchanged, "the binary at "+path+" is the running build")
	}
	// The conditions here and in describe are if statements, not switch
	// cases, so that coverage profiles, and the mutation ratchet, see them.
	report, err := describe(ctx, path, d.log)
	if err != nil {
		return "", refuse(ipc.RefusalTargetUnusable, "the binary at "+path+" did not describe itself: "+err.Error())
	}
	if report.BuildID != id {
		return "", refuse(ipc.RefusalTargetUnusable, "the binary at "+path+" reports build "+report.BuildID+
			", but its file has build "+id+"; it changed while it was checked")
	}
	if d.schema < report.Store.MinSchema || d.schema > report.Store.MaxSchema {
		return "", refuse(ipc.RefusalSchemaUnsupported, "the binary at "+path+" opens store schema versions "+
			strconv.Itoa(report.Store.MinSchema)+" to "+strconv.Itoa(report.Store.MaxSchema)+", and the store is at version "+
			strconv.Itoa(d.schema))
	}
	return id, nil
}

func refuse(reason ipc.RefusalReason, message string) *ipc.DrainRefusal {
	return &ipc.DrainRefusal{Reason: reason, Message: message}
}

// describe runs `<path> version --json` with no environment and returns
// its report. The run is bounded in time and output, so a binary that
// hangs or floods cannot hold the drain.
func describe(ctx context.Context, path string, log *slog.Logger) (ipc.VersionReport, error) {
	ctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()
	stdout, stderr := procexec.NewBuffer(maxReport), procexec.NewBuffer(maxReportErr)
	p, err := procexec.Start(ctx, procexec.Spec{Path: path, Args: []string{"version", "--json"}, Stdout: stdout, Stderr: stderr})
	if err != nil {
		return ipc.VersionReport{}, err
	}
	err = p.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		log.InfoContext(ctx, "the binary at the launch path wrote to stderr", slog.String("path", path), slog.String("stderr", msg))
	}
	if ctx.Err() != nil {
		return ipc.VersionReport{}, errors.New("it did not finish within " + describeTimeout.String())
	}
	if err != nil {
		return ipc.VersionReport{}, err
	}
	if stdout.Dropped() > 0 {
		return ipc.VersionReport{}, errors.New("it wrote more than " + strconv.Itoa(maxReport) + " bytes")
	}
	var r ipc.VersionReport
	if err := json.Unmarshal([]byte(stdout.String()), &r); err != nil {
		return ipc.VersionReport{}, errx.Wrap("its report does not decode", err)
	}
	return r, nil
}
