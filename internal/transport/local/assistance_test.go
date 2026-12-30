package local_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func (r *recorder) AssistanceSettings(_ context.Context, _ application.Actor, ws domain.WorkspaceID, g domain.GroupID) (
	application.AssistanceSettings, error,
) {
	return application.AssistanceSettings{Policy: application.AssistancePolicy{Group: g.String(), Workspace: ws.String()}}, r.fail
}

func (r *recorder) SetAssistance(_ context.Context, _ application.Actor, cmd application.SetAssistance) (
	application.MutationResult, error,
) {
	res, err := r.done(application.CommandSetAssistance, cmd)
	res.Entity = application.AssistancePolicy{
		Workspace: cmd.Workspace.String(), Group: cmd.Group.String(),
		Revision: cmd.Expected + 1, Excluded: cmd.Excluded,
	}
	return res, err
}

func (r *recorder) CollectionGuide(_ context.Context, _ application.Actor, _ domain.WorkspaceID, id domain.TaskID) (
	application.CollectionGuide, error,
) {
	r.note("ReadGuide", id)
	return application.CollectionGuide{Revision: 2, Items: []application.CollectItem{{Field: "issue"}}}, r.fail
}

func (r *recorder) AssistScopes(_ context.Context, _ application.Actor, _ domain.WorkspaceID, id domain.TaskID, scope domain.Scopes) (
	[]application.AssistScope, error,
) {
	r.note("Scopes", id, scope)
	return []application.AssistScope{{ConnectionID: recordedID, Capability: "delta", Scheduled: true, Resource: "inbox"}}, r.fail
}

type guideRunner struct{}

func (guideRunner) Assist(_ context.Context, _ application.Actor, _ domain.WorkspaceID, _ domain.TaskID, p ipc.AssistParams) (
	ipc.AssistResult, error,
) {
	out := ipc.AssistResult{Guide: application.CollectionGuide{Revision: 3}}
	if p.Mode == "gather" {
		out.Requested = 1
	}
	return out, nil
}

func TestAssistanceWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	wake := make(chan struct{}, 1)
	r, s := recorded(c, func(cfg *local.Config) { cfg.Assistant = guideRunner{}; cfg.SourceWake = wake })
	const task = `,"task_id":"` + recordedID + `"`
	const group = `,"group_id":"` + recordedID + `"`
	got := r.transcript(s, []exchange{
		{ipc.MethodAssistanceGet, group},
		{ipc.MethodAssistanceSet, group + withKey + `,"expected_revision":2,"excluded":["key/` + recordedID + `"]`},
		{ipc.MethodCollectItems, task},
		{ipc.MethodTasksAssist, task + `,"mode":"remind"`},
	})
	c.Assert(got, qt.Contains, `"guide":{"revision":3`)
	c.Assert(len(wake), qt.Equals, 0)
	got += r.transcript(s, []exchange{{ipc.MethodTasksAssist, task + `,"mode":"gather"`}})
	for _, fragment := range []string{
		`"policy":{"workspace_id":"` + wsID + `","group_id":"` + recordedID, `"assistance":{"workspace_id"`,
		`"revision":3,"excluded":["key/` + recordedID, "ReadGuide " + recordedID, "Scopes " + recordedID, `"field":"issue"`, `"requested":1`,
	} {
		c.Assert(got, qt.Contains, fragment)
	}
	c.Assert(len(wake), qt.Equals, 1)
	r, s = recorded(c, func(*local.Config) {})
	invalid := r.transcript(s, []exchange{
		{ipc.MethodAssistanceGet, `,"group_id":21`},
		{ipc.MethodAssistanceGet, `,"group_id":"invalid"`},
		{ipc.MethodAssistanceSet, withKey + `,"expected_revision":"1"`},
		{ipc.MethodAssistanceSet, group},
		{ipc.MethodAssistanceSet, withKey + `,"expected_revision":2`},
		{ipc.MethodAssistanceSet, withKey + `,"excluded":null,"expected_revision":2`},
		{ipc.MethodAssistanceSet, withKey + `,"excluded":[]`},
		{ipc.MethodAssistanceSet, withKey + `,"excluded":[],"expected_revision":null`},
		{ipc.MethodAssistanceSet, group + `,"expected_revision":2,"excluded":[]`},
		{ipc.MethodCollectItems, `,"task_id":17`},
		{ipc.MethodCollectItems, `,"task_id":"bad"`},
		{ipc.MethodTasksAssist, `,"task_id":17`},
		{ipc.MethodTasksAssist, `,"task_id":"bad"`},
		{ipc.MethodTasksAssist, task + `,"mode":"off"`},
		{ipc.MethodTasksAssist, task + `,"mode":"gather"`},
	})
	c.Assert(invalid, qt.Not(qt.Contains), "< {")
	c.Assert(invalid, qt.Not(qt.Contains), "  assistance.set ")
	cleared := r.transcript(s, []exchange{{ipc.MethodAssistanceSet, withKey + `,"expected_revision":0,"excluded":[]`}})
	c.Assert(cleared, qt.Contains, `"excluded":[]`)
}
