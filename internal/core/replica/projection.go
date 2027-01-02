package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// A projection is disposable. Neither the scheduler nor source, inference,
// channel or process adapters are ever started against it.
type projection struct {
	db         *sqlite.Store
	service    *application.Service
	dispatcher *local.Server
	owner      application.Actor
	dir        string
}

func (p *projection) close() error {
	p.service.Close()
	return errors.Join(p.db.Close(), os.RemoveAll(p.dir))
}

// Never open the immutable snapshot directly for writes.
func (e *Engine) project(ctx context.Context, j journal) (*projection, error) {
	dir, err := os.MkdirTemp(cacheDir(e.cfg.Dir), ".view-")
	if err != nil {
		return nil, err
	}
	p, err := e.load(ctx, dir, j)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return p, nil
}

func (e *Engine) load(ctx context.Context, dir string, j journal) (*projection, error) {
	opts := sqlite.Options{Path: filepath.Join(dir, "projection.sqlite"), BuildID: e.cfg.BuildID, Clock: e.cfg.Clock, IDs: ids.Random()}
	data, err := sqlite.Restore(ctx, filepath.Join(cacheDir(e.cfg.Dir), j.Snapshot), opts, nil)
	if err != nil {
		return nil, err
	}
	info := data.Info
	if info.StoreID != j.Store || info.Workspace != e.ws || info.AuthorityEpoch != j.Epoch || data.Manifest.ChangeSeqs[j.Workspace] != j.Seq {
		return nil, remote.ErrAuthority
	}
	db, err := sqlite.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	zones := tz.NewDatabase()
	svc := application.New(application.Config{
		ReplicaIDs: PlanIDs,
		Store:      db, Clock: e.cfg.Clock, IDs: ids.Random(), Lineage: info.AuthorityLineage,
		Version: "replica", BuildID: e.cfg.BuildID, Zones: zones,
	})
	actor := application.Actor{Principal: info.Owner, LocalClient: "taskline-replica"}
	server := local.NewServer(local.Config{Service: svc, Actor: actor, Clock: e.cfg.Clock, Zones: zones, Boot: "projection"})
	return &projection{db: db, service: svc, dispatcher: server, owner: actor, dir: dir}, nil
}

func (p *projection) invoke(ctx context.Context, cmd remote.Command) (any, error) {
	return p.dispatcher.Project(ctx, p.owner, cmd.Method, cmd.Params)
}

func (p *projection) detail(ctx context.Context, cmd remote.Command) jsontext.Value {
	var keys struct {
		Workspace string `json:"workspace_id"`
		ID        string `json:"id"`
		Task      string `json:"task_id"`
	}
	if json.Unmarshal(cmd.Params, &keys) != nil {
		return nil
	}
	if keys.Task != "" {
		keys.ID = keys.Task
	}
	if keys.ID == "" {
		return nil
	}
	result := p.current(ctx, cmd.Method, keys.Workspace, keys.ID)
	if result == nil {
		return nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil
	}
	return raw
}

// Rebuild from a full snapshot on a gap or changed feed. Unknown outcomes
// must consult the server ledger before becoming conflicts.
func (e *Engine) rebuild(ctx context.Context, j journal) error {
	p, err := e.project(ctx, j)
	if err != nil {
		return err
	}
	j.Queue = slices.Clone(j.Queue)
	for i := range j.Queue {
		q := &j.Queue[i]
		q.Current = p.detail(ctx, q.Command)
	}
	blocked := blockedIDs{}
	for i := range j.Queue {
		q := &j.Queue[i]
		blocked.inspect(q)
		if q.Phase == conflict {
			continue
		}
		rctx := application.WithRequestID(ctx, "projection-"+strconv.Itoa(i))
		if _, applyErr := p.apply(rctx, q); applyErr != nil && q.Phase == pending {
			if ctx.Err() != nil {
				return errors.Join(ctx.Err(), p.close())
			}
			if errors.Is(applyErr, application.ErrRevisionConflict) {
				p.reconcile(rctx, q)
			} else {
				q.Phase = conflict
				q.Reason = "the change is no longer valid"
			}
			blocked.inspect(q)
		}
	}
	for i := range j.Queue {
		if j.Queue[i].Phase != conflict {
			j.Queue[i].Current = nil
		}
	}
	if saveErr := e.save(j); saveErr != nil {
		return errors.Join(saveErr, p.close())
	}
	closeErr := e.closeView()
	e.view = p
	return closeErr
}

// Supports filters available commands. The cache never serves enrollment, secrets, administration or
// implementation-specific methods such as local backup and restore.
func (*Engine) Supports(method string) bool {
	switch method {
	case ipc.MethodHello, ipc.MethodDrain, ipc.MethodReplicaStatus, ipc.MethodReplicaResolve:
		return true
	default:
		return readable(method) || writable(method)
	}
}

func readable(m string) bool {
	switch m {
	case ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodTasksList, ipc.MethodChangesList,
		ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsGet, ipc.MethodContactsList,
		ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodContextChanges, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
		ipc.MethodReviewsList, ipc.MethodAlertsList, ipc.MethodAttentionGet, ipc.MethodAssistanceGet,
		ipc.MethodProposalsList, ipc.MethodCollectItems, ipc.MethodSourcesList, ipc.MethodSourcesRuns,
		ipc.MethodSourcesMetrics, ipc.MethodCredentialsList, ipc.MethodChannelsList, ipc.MethodChannelsGet:
		return true
	default:
		return false
	}
}

func writable(m string) bool {
	switch m {
	case ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksComplete, ipc.MethodTasksReopen,
		ipc.MethodTasksCancel, ipc.MethodTasksSetStatus, ipc.MethodTasksArchive, ipc.MethodTasksUnarchive,
		ipc.MethodTasksDelete, ipc.MethodTasksRestore, ipc.MethodTasksMove, ipc.MethodTasksMerge, ipc.MethodTasksSplit,
		ipc.MethodTasksAssignOrganization, ipc.MethodTasksAddLink, ipc.MethodTasksUpdateLink, ipc.MethodTasksRemoveLink,
		ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact, ipc.MethodOrganizationsCreate, ipc.MethodOrganizationsRename,
		ipc.MethodGroupsCreate, ipc.MethodGroupsUpdate, ipc.MethodGroupsMove, ipc.MethodGroupsArchive, ipc.MethodGroupsUnarchive,
		ipc.MethodGroupsDelete, ipc.MethodContactsCreate, ipc.MethodContactsUpdate, ipc.MethodContactsDelete,
		ipc.MethodContextPark, ipc.MethodContextResume, ipc.MethodContextFeedback, ipc.MethodContextMarkSeen,
		ipc.MethodContextItemsRecord, ipc.MethodReviewsSet, ipc.MethodReviewsResolve, ipc.MethodAttentionSet,
		ipc.MethodAssistanceSet, ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete,
		ipc.MethodRemindersAcknowledge, ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze,
		ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss, ipc.MethodProposalsAssociate,
		ipc.MethodProposalsSeparate, ipc.MethodSourcesSetSchedule:
		return true
	default:
		return false
	}
}

func (p *projection) reconcile(ctx context.Context, q *proposal) {
	current := p.detail(ctx, q.Command)
	_, rev, clean := rebase(*q, current)
	if clean {
		next, err := replacement(*q, current, rev)
		if err == nil {
			if _, applyErr := p.invoke(ctx, next.Command); applyErr == nil {
				*q = next
				return
			}
		}
	}
	q.Phase = conflict
	q.Reason = "revision or dependency changed"
}

// Owner supplies the native socket's principal at startup.
func (e *Engine) Owner() application.Actor {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.view.owner
}

// StoreID identifies the bound server database.
func (e *Engine) StoreID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.Store
}

// PlanIDs scopes linked identities to a single mutation and purpose.
// Never use this source for authentication or enrollment material.
func PlanIDs(seed string) application.IDSource { return ids.NewSequence(seed) }
