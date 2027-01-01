package core

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type noteAssistant struct {
	noteAnalyzer
	opts     Options
	rotation sync.Mutex
	last     map[domain.TaskID]string
}

// Assist has no control over capture. It can only read a task that was
// already committed. A failed model or source leaves the checklist usable.
func (a *noteAssistant) Assist(ctx context.Context, actor application.Actor, ws domain.WorkspaceID,
	id domain.TaskID, p ipc.AssistParams,
) (ipc.AssistResult, error) {
	var result ipc.AssistResult
	scopes, err := a.svc.AssistScopes(ctx, actor, ws, id, domain.ScopeWrite)
	if err != nil {
		return result, err
	}
	result.Guide, err = a.svc.CollectionGuide(ctx, actor, ws, id)
	if err != nil {
		return result, err
	}
	result.Scopes = slices.DeleteFunc(scopes, func(v application.AssistScope) bool {
		return slices.Contains(p.ExcludeSources, v.ConnectionID)
	})
	bounded, cancel := context.WithTimeout(ctx, analysisDuration())
	defer cancel()
	if p.Mode == "gather" {
		a.gather(bounded, actor, ws, id, &result)
	}
	if result.Guide.RunID == "" && actor.Client.IsZero() {
		if err = a.tailor(bounded, actor, ws, id); err != nil {
			result.Incomplete = true
		}
		result.Guide, err = a.svc.CollectionGuide(ctx, actor, ws, id)
	}
	return result, err
}

func (a *noteAssistant) gather(ctx context.Context, actor application.Actor, ws domain.WorkspaceID,
	id domain.TaskID, out *ipc.AssistResult,
) {
	adapters, err := sourceAdapters(a.opts, a.svc)
	if err != nil {
		out.Incomplete = true
		return
	}
	runner, err := collector.New(collector.Config{Core: a.svc, Adapters: adapters, Owner: actor, Clock: a.opts.Clock, MaxPages: 2})
	if err != nil {
		out.Incomplete = true
		return
	}
	const maxScopes = 12
	a.rotate(id, out.Scopes)
	for i, v := range out.Scopes {
		if ctx.Err() != nil || i >= maxScopes {
			out.Incomplete = true
			break
		}
		a.advance(id, v)
		if v.Scheduled {
			if err := a.svc.QueueGather(ctx, actor, ws, id, v); err != nil {
				out.Incomplete = true
				continue
			}
			out.Requested++
			continue
		}
		// A delegated client can request existing schedules. It never gets a
		// private connection launch privilege from the owner's registration.
		if !actor.Client.IsZero() {
			out.Incomplete = true
			continue
		}
		out.Requested++
		if !scanNote(ctx, runner, ws, id, v) {
			out.Incomplete = true
		}
	}
}

func scanNote(ctx context.Context, runner *collector.Collector, ws domain.WorkspaceID, id domain.TaskID, v application.AssistScope) bool {
	cid, err := domain.ParseSourceConnectionID(v.ConnectionID)
	if err != nil {
		return false
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := runner.Scan(bounded, collector.Job{
		Workspace: ws, Connection: cid, Resource: v.Resource,
		Capability: domain.AcquisitionCapability(v.Capability), GatherTask: id,
	})
	return err == nil && !result.InFlight && !result.Selective
}

// Advance on attempts, including unavailable profiles, so a failed read
// or a short deadline cannot starve the same later resources every time.
func (a *noteAssistant) advance(id domain.TaskID, scope application.AssistScope) {
	a.rotation.Lock()
	defer a.rotation.Unlock()
	if a.last == nil || len(a.last) >= 512 {
		a.last = map[domain.TaskID]string{}
	}
	a.last[id] = scope.ConnectionID + "/" + scope.Resource
}

func (a *noteAssistant) rotate(id domain.TaskID, scopes []application.AssistScope) {
	a.rotation.Lock()
	previous := a.last[id]
	a.rotation.Unlock()
	key := func(v application.AssistScope) string { return v.ConnectionID + "/" + v.Resource }
	slices.SortFunc(scopes, func(a, b application.AssistScope) int { return strings.Compare(key(a), key(b)) })
	i := slices.IndexFunc(scopes, func(scope application.AssistScope) bool { return key(scope) > previous })
	if i == -1 {
		return // Wrap around after the last resource.
	}
	prefix := slices.Clone(scopes[:i])
	copy(scopes, scopes[i:])
	copy(scopes[len(scopes)-i:], prefix)
}
