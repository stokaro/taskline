// Package core wires the local core: the single-instance endpoint, the
// store, the command layer and the protocol server. It is the only place
// that holds all of them; `taskline core serve-local` calls [ServeLocal].
package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/github"
	"github.com/stokaro/taskline/internal/connectors/gmail"
	"github.com/stokaro/taskline/internal/connectors/jira"
	"github.com/stokaro/taskline/internal/connectors/linear"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/connectors/slack"
	"github.com/stokaro/taskline/internal/core/replica"
	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/logredact"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/storage/engine"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// StoreFile is the name of the database in the data directory.
const StoreFile = transfer.StoreFile

// HighWaterFile is the name of the file in the data directory that keeps
// the store's high-water mark, outside the database file
// (docs/migrations-and-sync.md §2). Its name does not start with the
// database's, so a copy of the database files does not take it along.
const HighWaterFile = "store-high-water-mark.json"

// BackupsDir is the directory in the data directory that keeps the
// automatic backups: the daily ones, the pre-migration ones and the
// recovery copies of restores (docs/migrations-and-sync.md §4).
const BackupsDir = "backups"

// purgeMinutes is how often a serving core runs its hourly pass: it
// purges the deleted tasks whose retention window has passed, after the
// purge at start, and makes the daily backup when it is due.
const purgeMinutes = 60

// dataDirMode keeps the data directory private to its owner.
const dataDirMode = 0o700

// probeTimeout bounds the handshake that decides whether a socket left
// behind belongs to a live server.
const probeTimeout = 2 * time.Second

// ErrAlreadyRunning reports that another core serves the same data
// directory. Starting a second one would make two writers.
var ErrAlreadyRunning = errx.NewSentinel("a core is already running")

// Options configures [ServeLocal].
type Options struct {
	// ServerID pins the activated server installation. Local stores leave it empty.
	ServerID string
	// Agents is provided only by the owner server under the process lock.
	Agents         *agents.Registry
	AgentJobs      agents.Dispatcher
	AgentBudgets   map[string]agents.Budget
	AgentDirectory string
	managed        *mcpaccess.Manager
	Paths          config.Paths
	BuildID        string
	// Version is the application version; audit records keep it with
	// the build ID.
	Version string
	Clock   clock.Clock
	IDs     ids.Source
	Logger  *slog.Logger
	// StartLog binds persistent observations for the duration of a
	// workspace, including the final flush before releasing its lock.
	StartLog func() func()
	// Ready, when set, is called once the core accepts connections.
	Ready func(socket string)
	// Handoff configures the handoff to the binary at the launch path.
	Handoff Handoff
	// Maintenance tracks maintenance operations; nil means none can run.
	Maintenance *Maintenance
	// DrainGrace bounds how long a drain waits for the requests that run
	// before the core abandons them ([local.Config.DrainGrace]). Zero
	// means [local.DefaultDrainGrace].
	DrainGrace time.Duration
	// Retention is how long Recently Deleted keeps a deleted task before
	// the purge removes it ([application.Service.PurgeDeleted]). Zero
	// means [application.DefaultRetention], 30 days.
	Retention time.Duration
	// Adapters overrides the built-in source adapters.
	Adapters collector.Adapters
	// Secrets keeps inference keys and source credentials outside the
	// store; nil refuses the commands that keep one.
	Secrets secrets.Store
	// ChannelSecrets keeps the secrets of the notification channels; nil
	// means Secrets, under the channels' own prefix. With either the core
	// runs the channels: it sends what is due and takes their updates.
	// Without both it runs none, and the channel commands that need a
	// secret fail.
	ChannelSecrets channels.SecretStore
	// ChannelAdapters are the adapters of the channel kinds; nil means the
	// built-in ones. Tests hand in fakes, so no test reaches a provider.
	ChannelAdapters []channels.Adapter

	// wrapStore, when set, wraps the store that the command layer uses.
	// Only the tests set it (export_internal_test.go), to watch what the
	// command layer writes or to hold a write.
	wrapStore func(application.Store) application.Store
}

// ServeLocal runs the local core until ctx is done, or until a client
// drains it and it replaces itself with the binary at its launch path
// (docs/architecture.md §5). It takes the single-instance lock before it
// opens the store, so it never shares the database with another core, and
// keeps the lock across that replacement. When the replacement does not
// happen before the exec, it serves again with the lock it holds. It
// returns only when it does not replace itself.
//
// A drain waits for the running requests for [Options.DrainGrace] at
// most. The requests still running then are abandoned: their contexts
// are canceled, which rolls back a write transaction they hold unless it
// was already committing, and the log names them; closing the store
// cancels a transaction still open. A handoff then goes on, and the exec ends them; a
// core that stops returns an error classified [local.ErrAbandoned] that
// names them, so the process exits with a status of its own.
func ServeLocal(ctx context.Context, opts Options) error {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Maintenance == nil {
		opts.Maintenance = new(Maintenance)
	}
	if err := opts.Handoff.check(); err != nil {
		return err
	}
	if err := os.MkdirAll(opts.Paths.DataDir, dataDirMode); err != nil {
		return errx.Wrap("create the data directory", err)
	}
	layout, err := runtime.Locate(opts.Paths.RuntimeBase, opts.Paths.DataDir)
	if err != nil {
		return err
	}
	ep, err := claim(ctx, layout, opts)
	if err != nil {
		return err
	}
	var abandoned error
	for {
		target, lost, err := serveWorkspace(ctx, opts, ep)
		abandoned = errors.Join(abandoned, lost)
		if err != nil || target == "" || ctx.Err() != nil {
			// The lock is still held, so a marker is this core's, or stale.
			return errors.Join(err, abandoned, runtime.RemoveMarker(layout), ep.Close())
		}
		// Abandoned requests do not stop a handoff: their transactions
		// were rolled back, and the exec ends them.
		if ep, err = handOff(ctx, opts, ep, target); err != nil {
			return errors.Join(err, abandoned)
		}
	}
}

// check reports a Handoff with a Path that misses what a handoff needs.
func (h Handoff) check() error {
	if h.Path != "" && (len(h.Args) == 0 || h.Environ == nil || h.Exec == nil) {
		return errors.New("the handoff to " + h.Path + " needs the arguments, the environment and the exec of the new image")
	}
	return nil
}

// claim takes the endpoint: the lock that the previous image of this
// process kept open across a handoff, or the lock in the data directory.
func claim(ctx context.Context, layout runtime.Layout, opts Options) (*runtime.Endpoint, error) {
	if opts.Handoff.Adopt {
		return adopt(ctx, layout, opts)
	}
	ep, err := runtime.Claim(ctx, layout, Probe(opts.Clock), opts.Clock)
	// Conditions in if statements rather than switch cases: coverage
	// profiles leave case expressions out, so the mutation ratchet would
	// count their mutants as not covered.
	if errors.Is(err, runtime.ErrProbed) {
		// Probes held the lock all along: no core holds it, so this is
		// not reported as one.
		return nil, err
	}
	if errors.Is(err, runtime.ErrLocked) {
		// The other core may use another runtime base, so its socket is
		// not necessarily this layout's.
		return nil, errx.Classify(errors.New("a core is already running for the data directory "+opts.Paths.DataDir), ErrAlreadyRunning)
	}
	if errors.Is(err, runtime.ErrEndpointInUse) {
		return nil, errx.Classify(errors.New("a core is already running on "+layout.Socket), ErrAlreadyRunning)
	}
	return ep, err
}

// adopt takes over the lock of the previous image of this process and
// checks the handoff marker: it must name this process and this build. A
// mismatch means that this image is not the build that was checked; it
// releases the lock, removes the marker and fails, and the next core
// starts the ordinary way. When the lock cannot be adopted, the marker is
// removed if it names this process, which then holds no lock.
func adopt(ctx context.Context, layout runtime.Layout, opts Options) (*runtime.Endpoint, error) {
	lock, err := runtime.Adopt(opts.Handoff.LockFD, layout.Lock)
	if err != nil {
		err = errx.Wrap("adopt the lock of the previous image", err, ErrHandoff)
		if m, rerr := runtime.ReadMarker(layout); rerr == nil && m.PID == os.Getpid() {
			err = errors.Join(err, runtime.RemoveMarker(layout))
		}
		return nil, err
	}
	if err := checkMarker(layout, opts.BuildID); err != nil {
		return nil, errors.Join(err, runtime.RemoveMarker(layout), lock.Release())
	}
	return runtime.ClaimHeld(ctx, layout, Probe(opts.Clock), lock)
}

func checkMarker(layout runtime.Layout, buildID string) error {
	m, err := runtime.ReadMarker(layout)
	if err != nil {
		return errx.Wrap("complete the handoff", err, ErrHandoff)
	}
	if m.PID != os.Getpid() {
		return errx.Classify(errors.New("the handoff marker names process "+strconv.Itoa(m.PID)+", not this one"), ErrHandoff)
	}
	if m.Target != buildID {
		return errx.Classify(errors.New("this binary is build "+buildID+", but the core checked build "+m.Target+
			"; the file at the launch path changed during the handoff"), ErrHandoff)
	}
	return nil
}

// serve opens the store and serves until the server stops. It returns the
// build ID of an honored drain, or "", and apart from err the requests
// that the drain abandoned ([local.Server.Abandoned]), which stop a core
// but not a handoff. While the store opens, which includes a migration,
// connections get a retryable answer that says so ([local.AnswerStarting]).
func serve(ctx context.Context, opts Options, ep *runtime.Endpoint) (target string, abandoned, err error) {
	log := opts.Logger
	boot, err := bootID(opts.IDs)
	if err != nil {
		return "", nil, err
	}
	starting := local.AnswerStarting(ctx, ep.Listener(), local.StartingConfig{Clock: opts.Clock, Logger: log, Boot: boot})
	storeOpts := sqlite.Options{
		Path: filepath.Join(opts.Paths.DataDir, StoreFile), BuildID: opts.BuildID, Clock: opts.Clock, IDs: opts.IDs,
		HighWaterMark: filepath.Join(opts.Paths.DataDir, HighWaterFile),
	}
	store, err := openAuthority(ctx, opts, storeOpts)
	if err != nil {
		return "", nil, errors.Join(err, starting.Stop())
	}
	defer func() { err = errors.Join(err, closeAuthority(opts, store)) }()
	info := store.Info()
	logOpened(ctx, log, info)
	// One database for the process: the zones a request resolves in are
	// read from disk once.
	zones := tz.NewDatabase()
	var appStore application.Store = store
	if opts.wrapStore != nil {
		appStore = opts.wrapStore(store)
	}
	// The hub hands each commit to the sessions that subscribed to its
	// workspace; it lives as long as the store it reads.
	hub := application.NewHub(application.HubConfig{Store: appStore})
	cfg := application.Config{
		Store: appStore, Clock: opts.Clock, IDs: opts.IDs, Lineage: info.AuthorityLineage, Tokens: tokenFiles{paths: opts.Paths},
		Logger: log, Version: opts.Version, BuildID: opts.BuildID, Zones: zones, Publisher: hub,
	}
	opts.bindAuthority(&cfg, info)
	svc := application.New(cfg)
	// The rules of a zone may have changed since the last start; while the
	// pass runs, connections still get the starting answer. So do they
	// while the first purge of deleted tasks runs.
	reconcileDeadlines(ctx, svc, info.Owner, boot, log)
	reconcileReminders(ctx, svc, info.Owner, boot+"-0", log)
	purgeDeleted(ctx, svc, info.Owner, boot+"-0", retention(opts), log)
	// No command runs yet, so a key that no credential names is one a
	// crashed command left behind, not one a running command has written
	// but not committed.
	sweepCredentialSecrets(ctx, svc, boot+"-0", log)
	settleAbandonedAttempts(ctx, svc, boot+"-0", log)
	// Each hourly pass has a request ID of its own, boot-0.n, which no
	// request takes either. One goroutine runs the passes, one at a time.
	// A core that serves for weeks closes the reminders whose time passed
	// in each pass, not only at its next start.
	pass := hourlyPass(svc, store, storeOpts, opts, info.Owner, boot)
	// Clients wait in the listen backlog from here on, so none sees the
	// starting answer once the marker is gone.
	if serr := starting.Stop(); serr != nil {
		return "", nil, serr
	}
	// The store is open, so a handoff that brought this image here is
	// complete; without one, a marker is stale. Removing the marker only
	// now keeps clients waiting while a new build migrates the store.
	err = runtime.RemoveMarker(ep.Layout)
	if err != nil {
		return "", nil, err
	}
	lo, hi, err := sqlite.SchemaRange()
	if err != nil {
		return "", nil, err
	}
	d := &decider{
		handoff: opts.Handoff, layout: ep.Layout, buildID: opts.BuildID, schema: info.SchemaVersion,
		maint: opts.Maintenance, clock: opts.Clock, log: log,
	}
	// Use the core's namespaced secret store unless the caller supplies a
	// separate store for the channels.
	opts.ChannelSecrets = channelStore(opts)
	chans := channelRunner(opts, svc, info.Owner)
	wake := make(chan struct{}, 1)
	analyzer := opts.analyzer(svc, info.StoreID)
	srv := local.NewServer(local.Config{
		Service: svc, Agents: opts.Agents,
		Actor:  application.Actor{Principal: info.Owner},
		Server: ipc.ServerInfo{BuildID: opts.BuildID, PID: os.Getpid()},
		Store:  ipc.StoreInfo{StoreID: info.StoreID, SchemaVersion: info.SchemaVersion, MinSchema: lo, MaxSchema: hi},
		Clock:  opts.Clock,
		Zones:  zones,
		Logger: log,
		// The domain class covers sqlite.ErrCorrupt, a subclass, and the
		// corrupt receipts the command layer finds.
		Corrupt:    []error{domain.ErrCorruptRecord},
		Boot:       boot,
		Drainer:    d,
		DrainGrace: opts.DrainGrace,
		Subscribe:  subscribeOn(hub),
		StoreOps:   storeOps{store: store, svc: svc, maint: opts.Maintenance},
		// The runner that serves the channels keeps their secrets too,
		// so the channels methods and the runner use one secret store.
		ChannelSecrets: channelControl(chans),
		SourceTokens:   sourceTokenWriter(opts.Secrets),
		MCP:            opts.managed,
		SourceWake:     wake,
		Analysis:       analyzer,
		Assistant:      &noteAssistant{noteAnalyzer: analyzer, opts: opts},
		MCPCheck:       analyzer.checkExternal,
	})
	log.InfoContext(ctx, "serving", slog.String("socket", ep.Socket), slog.String("store_id", info.StoreID))
	if opts.Ready != nil {
		opts.Ready(ep.Socket)
	}
	stopPurging := every(ctx, opts.Clock, purgeMinutes*time.Minute, pass)
	stopSources, err := startSources(ctx, opts, svc, info.Owner, boot, wake)
	if err != nil {
		stopPurging()
		svc.Close()
		return "", nil, err
	}
	stopChannels := func() {}
	if chans != nil {
		stopChannels = runChannels(ctx, chans, log)
	}
	err = srv.Serve(ctx, ep.Listener())
	stopChannels()
	// The server has drained, so no command runs any more, except those
	// it abandoned, whose contexts are canceled; a purge that runs ends
	// first. The denials that the service still counts in memory are
	// written before the store closes, and before a handoff replaces the
	// process.
	stopSources()
	stopPurging()
	svc.Close()
	log.InfoContext(ctx, "stopped")
	return srv.Target(), srv.Abandoned(), err
}

func sourceTokenWriter(store secrets.Store) local.SourceTokenStore {
	if store == nil {
		return nil
	}
	return connectorSecrets(store)
}

// reconcileDeadlines derives the overdue times of date deadlines again
// ([application.Service.ReconcileDeadlines]) under the request ID boot-0,
// which no request takes, since the server numbers requests from 1. A
// failure of the store ends the pass early: the core logs it and serves
// with the stored times, which the next start tries again, so a damaged
// row does not keep the core from starting.
func reconcileDeadlines(ctx context.Context, svc *application.Service, owner domain.PrincipalID, boot string, log *slog.Logger) {
	ctx = application.WithRequestID(ctx, boot+"-0")
	r, err := svc.ReconcileDeadlines(ctx, owner)
	attrs := application.RequestAttrs(ctx, slog.Int("checked", r.Checked), slog.Int("moved", r.Moved), slog.Int("skipped", r.Skipped))
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "stopped reconciling the overdue times of date deadlines",
			append(attrs, slog.String("error", err.Error()))...)
		return
	}
	if r.Moved > 0 || r.Skipped > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "reconciled the overdue times of date deadlines", attrs...)
	}
}

// sweepCredentialSecrets deletes the credential keys that no credential
// names ([application.Service.SweepCredentialSecrets]). A failure is
// logged; the core serves on, and the next start tries again.
func sweepCredentialSecrets(ctx context.Context, svc *application.Service, request string, log *slog.Logger) {
	ctx = application.WithRequestID(ctx, request)
	r, err := svc.SweepCredentialSecrets(ctx)
	attrs := application.RequestAttrs(ctx, slog.Int("kept", r.Kept), slog.Int("removed", r.Removed), slog.Int("failed", r.Failed))
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "stopped sweeping the credential keys",
			append(attrs, slog.String("error", err.Error()))...)
		return
	}
	if r.Removed > 0 || r.Failed > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "swept the credential keys no credential names", attrs...)
	}
}

// settleAbandonedAttempts settles the model attempts that a stopped core
// left open, at their whole reservation
// ([application.Service.SettleAbandonedAttempts]). A failure is logged;
// the budgets then keep those reservations until the next start.
func settleAbandonedAttempts(ctx context.Context, svc *application.Service, request string, log *slog.Logger) {
	ctx = application.WithRequestID(ctx, request)
	n, err := svc.SettleAbandonedAttempts(ctx)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "stopped settling the abandoned model attempts",
			application.RequestAttrs(ctx, slog.String("error", err.Error()))...)
		return
	}
	if n > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "settled the abandoned model attempts",
			application.RequestAttrs(ctx, slog.Int("settled", n))...)
	}
}

// retention is the retention window of Recently Deleted that opts set.
func retention(opts Options) time.Duration {
	if opts.Retention == 0 {
		return application.DefaultRetention()
	}
	return opts.Retention
}

// purgeDeleted purges the deleted tasks whose retention window has passed
// ([application.Service.PurgeDeleted]) under the request ID request. A
// failure of the store ends the pass: the core logs it and serves on, and
// the next pass tries again.
func purgeDeleted(ctx context.Context, svc *application.Service, owner domain.PrincipalID, request string, keep time.Duration,
	log *slog.Logger,
) {
	ctx = application.WithRequestID(ctx, request)
	r, err := svc.PurgeDeleted(ctx, owner, keep)
	attrs := application.RequestAttrs(ctx, slog.Int("purged", r.Tasks))
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "stopped purging deleted tasks", append(attrs, slog.String("error", err.Error()))...)
		return
	}
	if r.Tasks > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "purged deleted tasks whose retention window passed", attrs...)
	}
}

// backUpDaily makes the daily automatic backup in dir when it is due
// ([sqlite.Store.DailyBackup]), under the request ID request. A failure
// is logged, and the next hourly pass tries again; the latest verified
// backup stays.
func backUpDaily(ctx context.Context, store *sqlite.Store, opts sqlite.Options, dir, request string, log *slog.Logger) {
	ctx = application.WithRequestID(ctx, request)
	r, err := store.DailyBackup(ctx, dir, opts)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "the daily backup failed", application.RequestAttrs(ctx, slog.String("error", err.Error()))...)
		return
	}
	logDailyBackup(ctx, log, r)
}

// logOpened logs what opening the store did besides opening it: the
// migration and its backup, and the rebuild of a damaged search index
// ([sqlite.Info.SearchRebuilt]). A rebuilt index is a warning: the store
// serves, but something damaged its file.
func logOpened(ctx context.Context, log *slog.Logger, info sqlite.Info) {
	if info.Backup != "" {
		log.InfoContext(ctx, "migrated the store", slog.String("backup", info.Backup), slog.Int("schema", info.SchemaVersion))
	}
	if info.SearchRebuilt != "" {
		log.WarnContext(ctx, "rebuilt the search index from the tasks", slog.String("cause", info.SearchRebuilt))
	}
}

// logDailyBackup logs the daily backup the hourly pass made, if it made
// one, under the pass's request ID. A backup that rebuilt the search
// index of its copy is also a warning: the store's own index is damaged
// and is rebuilt when the core starts again.
func logDailyBackup(ctx context.Context, log *slog.Logger, r sqlite.DailyBackup) {
	if r.Path != "" {
		log.LogAttrs(ctx, slog.LevelInfo, "made the daily backup, which a restore check passed",
			application.RequestAttrs(ctx, slog.String("backup", r.Path), slog.Int("pruned", len(r.Pruned)))...)
	}
	if r.SearchRebuilt != "" {
		log.LogAttrs(ctx, slog.LevelWarn, "rebuilt the search index of the daily backup; the store rebuilds its own when the core starts again",
			application.RequestAttrs(ctx, slog.String("backup", r.Path), slog.String("cause", r.SearchRebuilt))...)
	}
}

// every runs run each time interval has passed on clk, until ctx is done
// or the returned function is called, which waits for a run in progress.
func every(ctx context.Context, clk clock.Clock, interval time.Duration, run func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	// The context is checked at the head of the loop and a failed sleep
	// ends it, so after a cancellation no inverted condition can keep the
	// loop calling run and leave stop waiting forever.
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if clock.Sleep(ctx, clk, interval) != nil {
				return
			}
			run(ctx)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// reconcileReminders makes done the reminders whose time passed while
// their task was not alertable ([application.Service.ReconcileReminders]),
// under the request ID of the start or of the hourly pass it runs in. A
// failure is logged and the core serves; the next pass tries again.
func reconcileReminders(ctx context.Context, svc *application.Service, owner domain.PrincipalID, request string, log *slog.Logger) {
	ctx = application.WithRequestID(ctx, request)
	n, err := svc.ReconcileReminders(ctx, owner)
	attrs := application.RequestAttrs(ctx, slog.Int("done", n))
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "stopped closing the reminders whose time passed", append(attrs, slog.String("error", err.Error()))...)
		return
	}
	if n > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "closed the reminders whose time passed", attrs...)
	}
}

// handOff replaces this process with the binary at the launch path. The
// server has stopped, which removed the socket, and the store is closed;
// the lock stays open across the exec.
//
// The exec is the point of no return: when it fails, this process has the
// limit on open files it started with ([procexec.Replace]), so handOff
// removes the marker, releases the lock and returns the error, and the
// process exits. Before the exec, nothing has changed: when the binary at
// the launch path is no longer the build that was checked, or the exec is
// refused before it runs, handOff reopens maintenance and listens again
// with the lock it holds, and the returned endpoint serves the running
// build. The marker stays until the store is open again, as after an
// exec, so clients keep waiting. A client that wants the new build drains
// again, which checks it anew.
func handOff(ctx context.Context, opts Options, ep *runtime.Endpoint, target string) (*runtime.Endpoint, error) {
	path := opts.Handoff.Path
	err := execTarget(ctx, opts, ep.Lock(), target)
	if !errors.Is(err, errNotExecuted) {
		return nil, errors.Join(errx.Wrap("hand off to "+path, err, ErrHandoff), runtime.RemoveMarker(ep.Layout), ep.Close())
	}
	opts.Logger.WarnContext(ctx, "did not hand off; serving the running build again", slog.String("path", path),
		slog.String("error", err.Error()))
	opts.Maintenance.reopen()
	next, err := runtime.ClaimHeld(ctx, ep.Layout, Probe(opts.Clock), ep.Lock())
	if err != nil {
		// ClaimHeld released the lock.
		return nil, errors.Join(err, runtime.RemoveMarker(ep.Layout))
	}
	return next, nil
}

// errNotExecuted classifies a handoff that stopped before the exec, with
// this process unchanged.
var errNotExecuted = errx.NewSentinel("the core did not execute the binary at its launch path")

// execTarget executes the binary at the launch path when it is still the
// build target. It returns only when it did not execute it; an error
// classified errNotExecuted says that the exec did not run.
func execTarget(ctx context.Context, opts Options, lock *runtime.Lock, target string) error {
	h := opts.Handoff
	// A child that starts while the lock descriptor is inheritable keeps
	// the lock for as long as it runs. The write lock on ForkLock keeps
	// every fork out until the exec, or until close-on-exec is set again
	// (syscall.ForkLock).
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()
	id, err := buildinfo.IDOf(h.Path)
	if err != nil {
		return errx.Wrap("check the binary at "+h.Path+" before the exec", err, errNotExecuted)
	}
	if id != target {
		return errx.Classify(errors.New("the binary at "+h.Path+" is build "+id+", not build "+target+
			", which was checked; it changed during the drain"), errNotExecuted)
	}
	fd, err := lock.Inheritable()
	if err != nil {
		return errx.Classify(err, errNotExecuted)
	}
	opts.Logger.InfoContext(ctx, "handing off", slog.String("path", h.Path), slog.String("target", target))
	err = h.Exec(h.Path, h.Args, h.Environ(fd))
	// The exec did not happen. The lock is closed on exec again while
	// forks are still held off: the core serves again, or it exits, and
	// then a child must not keep the lock from the next core. A core that
	// cannot close it on exec again does not serve again: it exits, which
	// releases the lock.
	if cerr := lock.CloseOnExec(); cerr != nil {
		return errors.Join(err, cerr)
	}
	if errors.Is(err, procexec.ErrNotReplaced) {
		return errx.Classify(err, errNotExecuted)
	}
	return err
}

// bootID returns 12 random hex digits that name this start of the core in
// its request IDs, so the IDs stay unique across restarts.
func bootID(source ids.Source) (string, error) {
	u, err := source.NewUUID()
	if err != nil {
		return "", errx.Wrap("choose the boot ID", err)
	}
	return strings.ReplaceAll(u.String(), "-", "")[:12], nil
}

// Run is [ServeLocal] for the running executable: the real clock, random
// IDs, the build ID and module version of the executable, a text log on
// stderr with MCP client tokens redacted, and "serving <socket>" on stdout
// once the core accepts connections. It hands off by executing the file it
// was started from with its own arguments, and adopts the lock that a
// previous image passed in [config.EnvHandoffLockFD]. A new image
// announces the socket again.
func Run(ctx context.Context, paths config.Paths, stdout, stderr io.Writer) error {
	build, err := buildinfo.Current()
	if err != nil {
		return err
	}
	bi, _ := debug.ReadBuildInfo()
	version := moduleVersion(bi)
	fd, adopt, err := config.HandoffLockFD(config.OS())
	if err != nil {
		return err
	}
	log := slog.New(logredact.Handler(slog.NewTextHandler(stderr, nil), domain.RedactClientTokens))
	store, err := defaultSecrets()
	if errors.Is(err, errNoSecretStore) {
		store, err = nil, nil
	}
	if err != nil {
		return err
	}
	return ServeLocal(ctx, Options{
		Secrets: store,
		Paths:   paths,
		BuildID: build.ID,
		Version: version,
		Clock:   clock.Real{},
		IDs:     ids.Random(),
		Logger:  log,
		Handoff: Handoff{
			Path: build.Path, Args: os.Args, Environ: config.HandoffEnviron, Exec: procexec.Replace, Adopt: adopt, LockFD: fd,
		},
		Ready: func(socket string) {
			// The line is how a supervisor learns the core is up; when it
			// cannot be written, the supervisor's timeout applies, and the
			// log says why.
			if _, err := io.WriteString(stdout, "serving "+socket+"\n"); err != nil {
				log.WarnContext(ctx, "could not announce the socket on stdout", slog.Any("error", err))
			}
		},
	})
}

// Version describes the running executable for `taskline version`: its
// build ID and module version, the protocol versions it speaks and the
// store schema versions it opens.
func Version() (ipc.VersionReport, error) {
	build, err := buildinfo.Current()
	if err != nil {
		return ipc.VersionReport{}, err
	}
	lo, hi, err := sqlite.SchemaRange()
	if err != nil {
		return ipc.VersionReport{}, err
	}
	bi, _ := debug.ReadBuildInfo()
	return ipc.VersionReport{
		BuildID: build.ID, Version: moduleVersion(bi), API: ipc.Supported(),
		Store: ipc.SchemaRange{MinSchema: lo, MaxSchema: hi},
	}, nil
}

// moduleVersion returns the main module's version in the build info, or
// "(devel)" for a build without one, as Go reports for a build outside a
// module. A nil bi is a binary without build info.
func moduleVersion(bi *debug.BuildInfo) string {
	if bi == nil || bi.Main.Version == "" {
		return "(devel)"
	}
	return bi.Main.Version
}

// Probe returns the handshake that runtime.Claim uses on a socket left
// behind. Any answer to hello, even an error, proves a live server, so the
// socket is not removed.
func Probe(c clock.Clock) runtime.Probe {
	return func(ctx context.Context, socket string) error {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		cl, err := local.Dial(ctx, socket, ipc.ClientInfo{Name: "taskline-probe"}, c)
		if _, ok := errors.AsType[*local.CallError](err); ok {
			return nil
		}
		if err != nil {
			return err
		}
		return cl.Close()
	}
}

// subscribeOn gives the server the subscriptions of hub. A failed
// subscription is a nil interface, never a nil *application.Subscription.
func subscribeOn(hub *application.Hub) local.SubscribeFunc {
	return func(ctx context.Context, actor application.Actor, q application.SubscribeChanges) (local.Subscription, error) {
		sub, err := hub.Subscribe(ctx, actor, q)
		if err != nil {
			return nil, err
		}
		return sub, nil
	}
}

// hourlyPass returns the hourly pass of a serving core. Each pass has a
// request ID of its own, boot-0.n, which no request takes, and one
// goroutine runs them, one at a time.
func hourlyPass(
	svc *application.Service, store *sqlite.Store, storeOpts sqlite.Options, opts Options, owner domain.PrincipalID, boot string,
) func(context.Context) {
	passes := 0
	return func(ctx context.Context) {
		passes++
		request := boot + "-0." + strconv.Itoa(passes)
		reconcileReminders(ctx, svc, owner, request, opts.Logger)
		purgeDeleted(ctx, svc, owner, request, retention(opts), opts.Logger)
		backUpDaily(ctx, store, storeOpts, filepath.Join(opts.Paths.DataDir, BackupsDir), request, opts.Logger)
	}
}

// sourceAdapters returns the adapters of opts, or else those of this
// build, which need a secret store for their keys.
func sourceAdapters(opts Options, svc *application.Service) (collector.Adapters, error) {
	if opts.Adapters != nil {
		return opts.Adapters, nil
	}
	var adapters []contract.Adapter
	if opts.Secrets != nil {
		keys := connectorSecrets(opts.Secrets)
		adapters = []contract.Adapter{
			github.New(keys, nil), gmail.New(keys, nil), jira.New(keys, nil), linear.New(keys, nil), slack.New(keys, nil),
		}
		if opts.ServerID == "" {
			adapters = append(adapters, collector.ManagedExternal(keys, svc, opts.managed), collector.External(keys, domain.EngineAgentCLI, svc))
		}
	}
	// The hosted core dispatches only explicitly registered remote profiles.
	// A transferred local profile can never select an executable here.
	if opts.ServerID != "" && opts.AgentJobs != nil {
		for _, acquisition := range []domain.AcquisitionEngine{domain.EngineMCP, domain.EngineAgentCLI} {
			adapters = append(adapters, collector.Delegated(acquisition, svc, opts.AgentJobs, opts.AgentBudgets))
		}
	}
	return contract.NewRegistry(adapters...)
}

// startSources starts the source scheduler under the request ID
// boot-0-sources, which no request takes, with the adapters of opts.
func startSources(
	ctx context.Context, opts Options, svc *application.Service, owner domain.PrincipalID, boot string, wake <-chan struct{},
) (stop func(), err error) {
	adapters, err := sourceAdapters(opts, svc)
	if err != nil {
		return nil, err
	}
	sources, err := newSourceScheduler(svc, adapters, owner, opts.Clock, opts.Logger)
	if err != nil {
		return nil, err
	}
	sources.wake = wake
	return runSources(application.WithRequestID(ctx, boot+"-0-sources"), sources), nil
}

func (opts *Options) bindSecrets(cfg *application.Config, storeID string) {
	if opts.Secrets != nil {
		cfg.Secrets = credentialSecrets{store: opts.Secrets, scope: storeID}
		opts.managed = mcpaccess.New(connectorSecrets(opts.Secrets))
	}
}

func openAuthority(ctx context.Context, opts Options, storeOpts sqlite.Options) (*sqlite.Store, error) {
	binding, err := transfer.Start(opts.Paths.DataDir, opts.ServerID)
	if err != nil {
		return nil, err
	}
	db, err := engine.Open(ctx, storeOpts, opts.ServerID)
	if err != nil {
		return nil, err
	}
	if matchErr := binding.Bind(ctx, opts.Paths.DataDir, opts.ServerID, db); matchErr != nil {
		return nil, errors.Join(matchErr, db.Close())
	}
	if opts.Agents != nil {
		if bindErr := opts.Agents.Bind(opts.AgentDirectory, opts.ServerID, db.Info().AuthorityEpoch, opts.Clock); bindErr != nil {
			return nil, errors.Join(bindErr, db.Close())
		}
	}
	return db, nil
}

func closeAuthority(opts Options, store *sqlite.Store) error {
	if opts.Agents != nil {
		opts.Agents.Close()
	}
	return store.Close()
}

func (opts *Options) bindAuthority(cfg *application.Config, info sqlite.Info) {
	if opts.ServerID != "" {
		cfg.ReplicaIDs = replica.PlanIDs
	}
	opts.Secrets = boundSecrets(opts.Secrets, info.AuthorityEpoch)
	opts.bindSecrets(cfg, info.StoreID)
}
