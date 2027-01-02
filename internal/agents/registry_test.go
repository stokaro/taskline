package agents_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

const (
	workerID = "00000000-0000-4000-8000-000000000001"
	endpoint = "tasks.example.org:8444"
)

func profile() agents.Grant {
	return agents.Grant{
		Connection: "00000000-0000-4000-8000-000000000002", Profile: "00000000-0000-4000-8000-000000000003",
		Resource: "team/alpha", Capability: "delta",
	}
}

func bind(t *testing.T, dir string, epoch int64) *agents.Registry {
	t.Helper()
	r := new(agents.Registry)
	qt.Assert(t, r.Bind(dir, "installation", epoch, clock.Real{}), qt.IsNil)
	t.Cleanup(r.Close)
	return r
}

func manage(t *testing.T, r *agents.Registry, action string, rev int64) agents.Result {
	t.Helper()
	cmd := agents.Command{Action: action, ID: workerID, Expected: rev}
	if action == "create" {
		cmd.Name = "Travel"
		cmd.Grants = []agents.Grant{profile()}
	}
	result, err := r.Manage(t.Context(), "owner", cmd)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, result.Agents, qt.HasLen, 1)
	return result
}

func TestAgentEnrollment(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	r := bind(t, dir, 2)
	ctx := t.Context()
	_, err := r.Connect(ctx, workerID, "unknown")
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	fresh := manage(t, r, "create", 0)
	c.Assert(fresh.Agents[0].State, qt.Equals, "awaiting_connection")
	c.Assert(len(fresh.Issued), qt.Equals, 47)
	c.Assert(fresh.Agents[0].Generation, qt.Equals, int64(1))
	saved, err := privfile.Read(filepath.Join(dir, "agents-2.json"), 1<<20)
	c.Assert(err, qt.IsNil)
	c.Assert(bytes.Contains(saved, []byte(fresh.Issued)), qt.IsFalse)
	c.Assert(fmt.Sprintf("%+v %#v %s", fresh, fresh, slog.AnyValue(fresh.Issued)), qt.Not(qt.Contains), string(fresh.Issued))
	c.Assert(manage(t, r, "status", 0).Issued, qt.Equals, agents.Token(""))
	_, err = r.Connect(ctx, workerID, agents.Token("tla_"+strings.Repeat("x", 43)))
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	_, err = r.Connect(ctx, profile().Profile, fresh.Issued)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	first, err := r.Connect(ctx, workerID, fresh.Issued)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Identity().Epoch, qt.Equals, int64(1))
	c.Assert(manage(t, r, "status", 0).Agents[0].State, qt.Equals, "connected")
	scope := first.Identity().Grants
	scope[0].Resource = "second"
	applied := 0
	apply := func(context.Context) error { applied++; return nil }
	c.Assert(first.Commit(scope[0], apply), qt.ErrorIs, agents.ErrDenied)
	c.Assert(first.Commit(profile(), apply), qt.IsNil)
	next, err := r.Connect(ctx, workerID, fresh.Issued)
	c.Assert(err, qt.IsNil)
	first.Close()
	c.Assert(first.Context().Err(), qt.ErrorIs, context.Canceled)
	c.Assert(first.Commit(profile(), apply), qt.ErrorIs, agents.ErrDenied)
	c.Assert(next.Commit(profile(), apply), qt.IsNil)
	c.Assert(next.Identity().Epoch, qt.Equals, int64(2))
	r.Close()
	c.Assert(next.Commit(profile(), apply), qt.ErrorIs, agents.ErrDenied)
	c.Assert(applied, qt.Equals, 2)
	r = bind(t, dir, 2)
	c.Assert(manage(t, r, "status", 0).Agents[0].State, qt.Equals, "disconnected")
	current, err := r.Connect(ctx, workerID, fresh.Issued)
	c.Assert(err, qt.IsNil)
	c.Assert(current.Identity().Epoch, qt.Equals, int64(3))
	other := bind(t, dir, 3)
	_, err = other.Connect(ctx, workerID, fresh.Issued)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
}

func TestAgentConcurrentRotation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "agents")
	r := bind(t, dir, 2)
	old := manage(t, r, "create", 0)
	ctx := t.Context()
	live, err := r.Connect(ctx, workerID, old.Issued)
	c.Assert(err, qt.IsNil)
	var wg sync.WaitGroup
	type outcome struct {
		result agents.Result
		err    error
	}
	var replies [8]outcome
	for i := range replies {
		wg.Go(func() {
			replies[i].result, replies[i].err = r.Manage(ctx, "owner", agents.Command{Action: "reset", ID: workerID, Expected: 1})
		})
	}
	wg.Wait()
	var token agents.Token
	for i := range replies {
		if replies[i].err != nil {
			c.Assert(replies[i].err, qt.ErrorIs, agents.ErrRevision)
			c.Assert(replies[i].result.Issued, qt.Equals, agents.Token(""))
			continue
		}
		c.Assert(token, qt.Equals, agents.Token(""))
		token = replies[i].result.Issued
		c.Assert(replies[i].result.Agents[0].Generation, qt.Equals, int64(2))
	}
	c.Assert(live.Context().Err(), qt.ErrorIs, context.Canceled)
	c.Assert(token, qt.Not(qt.Equals), old.Issued)
	_, err = r.Connect(ctx, workerID, old.Issued)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	for _, op := range []struct {
		action string
		rev    int64
	}{{"disable", 2}, {"delete", 4}} {
		stream, connectErr := r.Connect(ctx, workerID, token)
		c.Assert(connectErr, qt.IsNil)
		lease, cancel := context.WithCancel(stream.Context())
		result := manage(t, r, op.action, op.rev)
		c.Assert(lease.Err(), qt.ErrorIs, context.Canceled)
		cancel()
		c.Assert(result.Issued, qt.Equals, agents.Token(""))
		c.Assert(stream.Commit(profile(), func(context.Context) error { return nil }), qt.ErrorIs, agents.ErrDenied)
		_, err = r.Connect(ctx, workerID, token)
		c.Assert(err, qt.ErrorIs, agents.ErrDenied)
		if op.action == "disable" {
			manage(t, r, "enable", 3)
		}
	}
	r.Close()
	r = bind(t, dir, 2)
	tombstone := manage(t, r, "status", 0).Agents[0]
	c.Assert(tombstone.State, qt.Equals, "deleted")
	c.Assert(tombstone.Name, qt.Equals, "")
	c.Assert(tombstone.Grants, qt.HasLen, 0)
	_, err = r.Manage(ctx, "admin", agents.Command{ID: workerID, Action: "create", Name: "Replay"})
	c.Assert(err, qt.IsNotNil)
	_, err = r.Manage(ctx, "admin", agents.Command{ID: workerID, Action: "enable", Expected: tombstone.Revision})
	c.Assert(err, qt.ErrorIs, agents.ErrRevision)
	_, err = r.Connect(ctx, workerID, token)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
}

func TestAgentHost(t *testing.T) {
	c := qt.New(t)
	r := bind(t, filepath.Join(t.TempDir(), "agents"), 2)
	path := filepath.Join(t.TempDir(), "worker")
	first := manage(t, r, "create", 0)
	receipt, err := json.Marshal(first)
	c.Assert(err, qt.IsNil)
	for _, addr := range []string{"plain", "https://host:44", "host:0", "host:65536", "/local:400"} {
		c.Assert(agents.Enroll(path, addr, bytes.NewReader(receipt), agents.First), qt.ErrorIs, agents.ErrDenied)
	}
	c.Assert(agents.Enroll(path, endpoint, strings.NewReader("unregistered"), agents.First), qt.ErrorIs, agents.ErrDenied)
	c.Assert(agents.Enroll(path, endpoint, bytes.NewReader(receipt), agents.First), qt.IsNil)
	c.Assert(agents.Enroll(path, endpoint, bytes.NewReader(receipt), agents.First), qt.ErrorIs, agents.ErrDenied)
	c.Assert(agents.Enroll(path, endpoint, bytes.NewReader(receipt), agents.Replacement), qt.ErrorIs, agents.ErrDenied)
	host, err := agents.LoadHost(path)
	c.Assert(err, qt.IsNil)
	c.Assert(host.Token, qt.Equals, first.Issued)
	c.Assert(host.ID, qt.Equals, workerID)
	file, err := os.Stat(filepath.Join(path, "enrollment.json"))
	c.Assert(err, qt.IsNil)
	c.Assert(file.Mode().Perm(), qt.Equals, os.FileMode(0o600))
	second := manage(t, r, "reset", 1)
	receipt, err = json.Marshal(second)
	c.Assert(err, qt.IsNil)
	c.Assert(agents.Enroll(path, "another.test:4443", bytes.NewReader(receipt), agents.Replacement), qt.ErrorIs, agents.ErrDenied)
	c.Assert(agents.Enroll(path, endpoint, bytes.NewReader(receipt), agents.Replacement), qt.IsNil)
	host, err = agents.LoadHost(path)
	c.Assert(err, qt.IsNil)
	c.Assert(host.Token, qt.Equals, second.Issued)
	c.Assert(host.Version, qt.Equals, int64(2))
}

func TestAgentInvalidRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "agents")
	r := bind(t, dir, 1)
	c.Assert(r.Bind(dir, "installation", 1, clock.Real{}), qt.ErrorIs, agents.ErrClosed)
	result := manage(t, r, "create", 0)
	other := profile().Connection
	invalidGrant := profile()
	invalidGrant.Resource = " "
	for _, cmd := range []agents.Command{
		{Action: "create", ID: other, Name: "Travel"},
		{Action: "create", ID: other, Name: " "},
		{Action: "create", ID: other, Name: "Office", Expected: 1},
		{Action: "create", ID: other, Name: "Office", Grants: []agents.Grant{profile(), profile()}},
		{Action: "create", ID: other, Name: "Office", Grants: []agents.Grant{invalidGrant}},
		{Action: "create", ID: "not-an-id", Name: "Office"},
		{Action: "create", ID: other, Name: "Office", Grants: make([]agents.Grant, 33)},
		{Action: "reset", ID: other, Expected: 1},
		{Action: "reset", ID: workerID, Name: "Office", Expected: 1},
		{Action: "reset", ID: workerID, Grants: []agents.Grant{profile()}, Expected: 1},
		{Action: "reset", ID: workerID, Expected: 0},
		{Action: "list", ID: workerID},
		{Action: "status"},
		{Action: "status", ID: other},
		{Action: "unsupported", ID: workerID, Expected: 1},
	} {
		got, err := r.Manage(ctx, "owner", cmd)
		c.Assert(err, qt.IsNotNil)
		c.Assert(got.Issued, qt.Equals, agents.Token(""))
	}
	list := agents.Command{Action: "list"}
	_, err := r.Manage(ctx, "", list)
	c.Assert(err, qt.ErrorIs, agents.ErrClosed)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	_, err = r.Manage(stopped, "owner", list)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	_, err = r.Connect(stopped, workerID, result.Issued)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	got, err := r.Manage(ctx, "owner", list)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Agents, qt.DeepEquals, result.Agents)
	c.Assert(got.Issued, qt.Equals, agents.Token(""))
	stream, err := r.Connect(ctx, workerID, result.Issued)
	c.Assert(err, qt.IsNil)
	path := filepath.Join(dir, "agents-1.json")
	c.Assert(os.Rename(path, path+".previous"), qt.IsNil)
	c.Assert(os.Mkdir(path, 0o700), qt.IsNil)
	_, err = r.Manage(ctx, "owner", agents.Command{Action: "reset", ID: workerID, Expected: 1})
	c.Assert(err, qt.ErrorIs, agents.ErrClosed)
	c.Assert(stream.Context().Err(), qt.ErrorIs, context.Canceled)
	_, err = r.Manage(ctx, "owner", list)
	c.Assert(err, qt.ErrorIs, agents.ErrClosed)
	c.Assert(r.Bind(dir, "installation", 1, clock.Real{}), qt.ErrorIs, agents.ErrClosed)
	c.Assert(os.Remove(path), qt.IsNil)
	c.Assert(os.Rename(path+".previous", path), qt.IsNil)
	c.Assert(r.Bind(dir, "another", 1, clock.Real{}), qt.ErrorIs, agents.ErrClosed)
	c.Assert(os.WriteFile(path, []byte("{"), 0o600), qt.IsNil)
	c.Assert(r.Bind(dir, "installation", 1, clock.Real{}), qt.ErrorIs, agents.ErrClosed)
}

type lastSeenClock struct {
	clock.Real
	at time.Time
}

func (c *lastSeenClock) Now() time.Time { return c.at }

func TestLastSeenFencedAndRetained(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	r := new(agents.Registry)
	ts := &lastSeenClock{at: time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)}
	c.Assert(r.Bind(dir, "installation", 2, ts), qt.IsNil)
	grant := manage(t, r, "create", 0)
	old, err := r.Connect(t.Context(), workerID, grant.Issued)
	c.Assert(err, qt.IsNil)
	current, err := r.Connect(t.Context(), workerID, grant.Issued)
	c.Assert(err, qt.IsNil)
	ts.at = ts.at.Add(time.Minute)
	old.Observe()
	c.Assert(manage(t, r, "status", 0).Agents[0].LastSeen, qt.Equals, current.Identity().LastConnected)
	current.Observe()
	c.Assert(manage(t, r, "status", 0).Agents[0].LastSeen, qt.Equals, ts.at)
	current.Close()
	r.Close()
	current.Observe()
	restored := manage(t, bind(t, dir, 2), "status", 0).Agents[0]
	c.Assert(restored.LastSeen, qt.Equals, ts.at)
	c.Assert(restored.State, qt.Equals, "disconnected")
}
