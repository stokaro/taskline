package server_test

import (
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func TestServerProviderVault(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	cfg.ProviderKey = filepath.Join(t.TempDir(), "provider.key")
	c.Assert(cfg.Check(), qt.IsNotNil)
	c.Assert(cfg.Serve(t.Context()), qt.IsNotNil)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(cfg.ProviderKey, key, 0o600), qt.IsNil)
	c.Assert(cfg.Check(), qt.IsNil)
	base, stop := serve(t, cfg)
	visitor := browser{client: client, base: base, token: owner}
	var hello remote.Hello
	visitor.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, &hello)
	c.Assert(hello.Core.Methods, qt.Not(qt.Contains), ipc.MethodCredentialsAdd)
	ws := hello.Core.Workspaces[0].ID
	host, err := cfg.Dial(t.Context())
	c.Assert(err, qt.IsNil)
	var result ipc.MutationResult
	c.Assert(host.Call(t.Context(), ipc.MethodCredentialsAdd, ipc.AddCredentialParams{
		WorkspaceID: ws, IdempotencyKey: "1164c76a-3ca4-46b4-9f31-cf345c1de610", Name: "Synthetic",
		Provider: "anthropic", Models: []string{"test"}, Endpoints: []string{"https://api.example.test"}, Secret: "fixture-only",
	}, &result), qt.IsNil)
	c.Assert(host.Close(), qt.IsNil)
	stop()
	missing := cfg
	missing.ProviderKey = ""
	c.Assert(missing.Check(), qt.IsNotNil)
	base, stop = serve(t, cfg)
	defer stop()
	visitor.base = base
	var listed ipc.ListCredentialsResult
	visitor.call(t, ipc.MethodCredentialsList, ipc.ListCredentialsParams{WorkspaceID: ws}, &listed)
	c.Assert(listed.Credentials, qt.HasLen, 1)
	c.Assert(listed.Credentials[0].Name, qt.Equals, "Synthetic")
}

func TestOfflineBannerCompletion(t *testing.T) {
	c := qt.New(t)
	d := connectDevice(t)
	// A valid UUIDv7 receipt must not be used as a version 4 entity ID.
	create := ipc.CreateTaskParams{WorkspaceID: d.ws, IdempotencyKey: "00000000-0010-7000-8000-000000000001", Title: "Check passport"}
	result, ok := d.invoke(ipc.MethodTasksCreate, create).(ipc.MutationResult)
	c.Assert(ok, qt.IsTrue)
	id := result.Task.ID
	c.Assert(id, qt.Not(qt.Equals), create.IdempotencyKey)
	c.Assert(id[14], qt.Equals, byte('4'))
	d.invoke(ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: d.ws, ID: id, IdempotencyKey: d.uuid(), RemindAt: d.cfg.Clock.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	listing := ipc.ListAlertsParams{WorkspaceID: d.ws}
	var fromServer ipc.ListAlertsResult
	c.Assert(d.host.Call(t.Context(), ipc.MethodAlertsList, listing, &fromServer), qt.IsNil)
	c.Assert(fromServer.Upcoming, qt.HasLen, 1)
	banner := fromServer.Upcoming[0]
	deviceAlerts := func() []ipc.Alert {
		page, found := d.invoke(ipc.MethodAlertsList, listing).(ipc.ListAlertsResult)
		c.Assert(found, qt.IsTrue)
		return page.Upcoming
	}
	c.Assert(deviceAlerts(), qt.DeepEquals, fromServer.Upcoming)
	d.reset()
	cmd := ipc.CompleteTaskParams{
		WorkspaceID: d.ws, ID: id, IdempotencyKey: d.uuid(),
		OccurrenceID: banner.OccurrenceID, Generation: banner.Generation,
	}
	d.invoke(ipc.MethodTasksComplete, cmd)
	d.invoke(ipc.MethodTasksComplete, cmd)
	c.Assert(d.status().Pending, qt.Equals, 1)
	c.Assert(deviceAlerts(), qt.HasLen, 0)
	c.Assert(d.task(id).Status, qt.Equals, ipc.Status("open"))
	d.reset()
	c.Assert(deviceAlerts(), qt.HasLen, 0)
	d.peer.lose = ipc.MethodTasksComplete
	c.Assert(d.engine.Sync(t.Context()), qt.ErrorMatches, "response lost")
	c.Assert(d.task(id).Status, qt.Equals, ipc.Status("completed"))
	d.reset()
	c.Assert(d.engine.Sync(t.Context()), qt.IsNil)
	c.Assert(d.status().Pending, qt.Equals, 0)
	c.Assert(deviceAlerts(), qt.HasLen, 0)
	c.Assert(d.host.Call(t.Context(), ipc.MethodAlertsList, listing, &fromServer), qt.IsNil)
	c.Assert(fromServer.Upcoming, qt.HasLen, 0)
}
