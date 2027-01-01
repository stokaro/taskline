package mcpaccess

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/mcptools"
	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

func TestPrivateArgumentLimitsAndProposalRetention(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	e := fixture(c)
	req := e.request(c, "edit")
	msg := strings.Repeat("x", 8192-len(`{"message":""}`))
	req.Arguments["message"] = msg + "x"
	_, _, err := e.Invoke(ctx, e.conn, req, e.check)
	c.Assert(err, qt.ErrorIs, ErrRefused)
	req.Arguments["message"] = msg
	call, _, err := e.Invoke(ctx, e.conn, req, e.check)
	c.Assert(err, qt.IsNil)
	c.Assert(call.Arguments, qt.HasLen, 8192)
	e.configure(c)
	history, err := e.History(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(history, qt.DeepEquals, []Call{call})
	c.Assert(e.Approve(ctx, e.conn, call.ID, e.check), qt.ErrorIs, ErrRefused)
	c.Assert(e.Decline(ctx, connection(c, "2"), call.ID), qt.ErrorIs, ErrUnconfigured)
	c.Assert(e.Decline(ctx, e.conn, call.ID), qt.IsNil)
	c.Assert(e.Decline(ctx, e.conn, call.ID), qt.ErrorIs, ErrRefused)
	c.Assert(e.calls(c), qt.Equals, "")
}

func TestOnlyFinalCallsMayBeEvicted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := record{}
	for range 31 {
		c.Assert(r.appendCall(Call{State: "pending"}), qt.IsTrue)
	}
	c.Assert(r.appendCall(Call{State: callUnknown}), qt.IsTrue)
	c.Assert(r.appendCall(Call{ID: "rejected"}), qt.IsFalse)
	r.History[0].State = "declined"
	c.Assert(r.appendCall(Call{ID: "a", State: "pending"}), qt.IsTrue)
	c.Assert(r.History, qt.HasLen, 32)
	c.Assert(r.History[0].State, qt.Equals, "pending")
	r.History[6].State = callCompleted
	c.Assert(r.appendCall(Call{ID: "b", State: "pending"}), qt.IsTrue)
	c.Assert(r.History, qt.HasLen, 32)
	c.Assert(r.History[29].State, qt.Equals, callUnknown)
	c.Assert(r.History[30].ID, qt.Equals, "a")
	c.Assert(r.History[31].ID, qt.Equals, "b")
	c.Assert(r.appendCall(Call{}), qt.IsFalse)
}

func TestPrivateConfigAndNotificationBounds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := fixture(c)
	ctx := c.Context()
	status, err := e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Transport, qt.Equals, "stdio")
	raw := `{"endpoint":"https://tools.example.test"}`
	raw += strings.Repeat(" ", 16384-len(raw))
	c.Assert(e.Configure(ctx, e.conn, []byte(raw+" ")), qt.IsNotNil)
	c.Assert(e.Configure(ctx, e.conn, []byte(raw)), qt.IsNil)
	status, err = e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Transport, qt.Equals, "http")
	status.Notifications = make([]mcptools.Event, 39)
	status.Notifications[0].Name = "first"
	status.Notifications[1].Name = "second"
	for _, n := range []int{39, 40, 41} {
		status.observe(mcptools.Endpoint{}, mcpclient.Inspection{})
		c.Assert(status.Notifications, qt.HasLen, min(n, 40))
		c.Assert(status.Notifications[0].Name, qt.Equals, map[bool]string{true: "first", false: "second"}[n <= 40])
		status.Notifications = append(status.Notifications, mcptools.Event{})
	}
}

func TestSecretStoragePublishesCompletePartsOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	e := fixture(c)
	r, err := e.begin(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	r.Config.ClientID = ""
	data, err := json.Marshal(r.state)
	c.Assert(err, qt.IsNil)
	for _, n := range []int{partSize, partSize + 1, partSize * maxParts, partSize*maxParts + 1} {
		r.Config.Collect = e.cfg.Collect + strings.Repeat("a", n-len(data))
		if n > partSize*maxParts {
			c.Assert(e.save(ctx, r), qt.ErrorIs, errStorage)
			break
		}
		c.Assert(e.save(ctx, r), qt.IsNil)
		check, readErr := e.begin(ctx, e.conn)
		c.Assert(readErr, qt.IsNil)
		c.Assert(check.Parts, qt.Equals, (n-1)/partSize+1)
		c.Assert(check.Config.Collect, qt.Equals, r.Config.Collect)
	}
	c.Assert(location{Slot: 0, Parts: 0}.valid(), qt.IsFalse)
	c.Assert(location{Slot: 1, Parts: 33}.valid(), qt.IsFalse)
	c.Assert(location{Slot: 2, Parts: 1}.valid(), qt.IsFalse)
	c.Assert(e.clearParts(ctx, domain.SourceConnectionID{}, location{Parts: 1}, location{}), qt.IsNotNil)
	c.Assert(e.eraseSuperseded(ctx, &record{}), qt.IsNotNil)
}

func TestDisconnectErasesInterruptedUploadsInBothSlots(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	e := fixture(c)
	mem, ok := e.keys.(*memory)
	c.Assert(ok, qt.IsTrue)
	head, err := contract.SecretRef(e.conn.ID(), "mcp")
	c.Assert(err, qt.IsNil)
	legacy, err := contract.SecretRef(e.conn.ID(), "profile")
	c.Assert(err, qt.IsNil)
	mem.entries[legacy] = []byte("legacy")
	for slot := range 2 {
		for _, i := range []int{1, 31} {
			ref, refErr := location{Slot: slot}.ref(e.conn.ID(), i)
			c.Assert(refErr, qt.IsNil)
			mem.entries[ref] = []byte("stale credential")
		}
	}
	mem.fail = head
	c.Assert(e.Remove(ctx, e.conn), qt.ErrorIs, errStorage)
	mem.fail = legacy
	c.Assert(e.Remove(ctx, e.conn), qt.ErrorIs, errStorage)
	mem.fail = ""
	c.Assert(e.Remove(ctx, e.conn), qt.IsNil)
	status, err := e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Health, qt.Equals, "disconnected")
	c.Assert(mem.entries, qt.HasLen, 2)
}

func TestRemoteRejectsAnExpiredGrantAndUnauthenticatedFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := fixture(c)
	ctx, cancel := context.WithCancel(c.Context())
	cancel()
	c.Assert(e.authClient().Timeout, qt.Equals, 12*time.Second)
	r, err := e.begin(c.Context(), e.conn)
	c.Assert(err, qt.IsNil)
	r.Config = config{Endpoint: "https://tools.example.test/mcp"}
	_, err = e.remote(ctx, r, nil)
	c.Assert(err, qt.IsNotNil)
	r.OAuth = &authorization{}
	c.Assert(e.save(c.Context(), r), qt.IsNil)
	_, err = e.remote(c.Context(), r, nil)
	c.Assert(err, qt.ErrorIs, ErrLogin)
}

func TestVerifiedLaunchersFindTheirRuntimeWithoutInheritingTheOwnerPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		cfg := config{Executable: dir + "/npx", Arguments: []string{"-y", "@modelcontextprotocol/server-slack@0.6.2"}}
		c.Assert(cfg.stdio().Env, qt.DeepEquals, []string{"PATH=/usr/bin:/bin:" + dir})
		cfg.Arguments[1] = "untrusted"
		c.Assert(cfg.stdio().Env, qt.DeepEquals, []string{"PATH=/usr/bin:/bin"})
	}
}

func TestStorageDamageCannotResetToolPermissions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	e := fixture(c)
	mem, ok := e.keys.(*memory)
	c.Assert(ok, qt.IsTrue)
	head, err := contract.SecretRef(e.conn.ID(), "mcp")
	c.Assert(err, qt.IsNil)
	raw, err := json.Marshal(e.cfg)
	c.Assert(err, qt.IsNil)
	c.Assert(e.Set(ctx, e.conn, "absent", "read"), qt.IsNotNil)
	mem.entries[head] = []byte("bad record")
	c.Assert(e.Set(ctx, e.conn, "*", "read"), qt.ErrorIs, errStorage)
	_, err = e.Status(ctx, e.conn)
	c.Assert(err, qt.ErrorIs, errStorage)
	c.Assert(e.Configure(ctx, e.conn, raw), qt.ErrorIs, errStorage)
	c.Assert(e.Remove(ctx, e.conn), qt.ErrorIs, errStorage)
	delete(mem.entries, head)
	status, err := e.Status(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(status.Health, qt.Equals, "unconfigured")
	mem.fail, err = location{Slot: 0}.ref(e.conn.ID(), 31)
	c.Assert(err, qt.IsNil)
	c.Assert(e.Remove(ctx, e.conn), qt.ErrorIs, errStorage)
}

func TestUncertainReadsDoNotBlockTheQueue(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := record{}
	for range 31 {
		c.Assert(r.appendCall(Call{Class: mcptools.Write, State: callUnknown}), qt.IsTrue)
	}
	c.Assert(r.appendCall(Call{State: callUnknown, Class: mcptools.Read}), qt.IsTrue)
	c.Assert(r.appendCall(Call{ID: "fresh", State: "pending", Class: mcptools.Write}), qt.IsTrue)
	c.Assert(r.History[0].Class, qt.Equals, mcptools.Write)
	c.Assert(r.History[31].ID, qt.Equals, "fresh")
	c.Assert(r.appendCall(Call{}), qt.IsFalse)
}
