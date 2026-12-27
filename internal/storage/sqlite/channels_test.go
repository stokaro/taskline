package sqlite_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (f *fixture) channelID() domain.ChannelID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.ChannelIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

// channelService is a service over s with the entropy of pairing codes.
func (f *fixture) channelService(s *sqlite.Store) *application.Service {
	svc := application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Zones: zonesOf{},
		Random: bytes.NewReader(bytes.Repeat([]byte("pairing-entropy-"), 64)),
	})
	f.c.Cleanup(svc.Close)
	return svc
}

// zonesOf accepts the zones the channel tests name.
type zonesOf struct{}

func (zonesOf) Load(name string) (*time.Location, error) {
	if name == "UTC" || name == "Europe/Prague" {
		return time.UTC, nil
	}
	return nil, errors.New("no zone " + name)
}

func (f *fixture) newChannel(s *sqlite.Store, name string, opts ...func(*domain.NewChannel)) domain.Channel {
	f.c.Helper()
	in := domain.NewChannel{
		ID: f.channelID(), WorkspaceID: s.Info().Workspace, Name: name, Kind: domain.ChannelTelegram, At: f.clock.Now(), By: s.Info().Owner,
	}
	for _, opt := range opts {
		opt(&in)
	}
	ch, err := domain.CreateChannel(in, zonesOf{})
	f.c.Assert(err, qt.IsNil)
	return ch
}

func (f *fixture) storedOrg(s *sqlite.Store, name string) domain.OrganizationID {
	f.c.Helper()
	id := f.orgID()
	_, err := f.service(s).CreateOrganization(bounded(f.c), application.Actor{Principal: s.Info().Owner},
		application.CreateOrganization{Workspace: s.Info().Workspace, Key: f.key(), ID: id, Name: name})
	f.c.Assert(err, qt.IsNil)
	return id
}

func readChannel(c *qt.C, s *sqlite.Store, id domain.ChannelID) (application.StoredChannel, error) {
	c.Helper()
	var out application.StoredChannel
	err := s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		got, err := tx.Channel(ctx, s.Info().Workspace, id)
		out = got
		return err
	})
	return out, err
}

func sameChannel(a, b domain.Channel) bool { return reflect.DeepEqual(a.Record(), b.Record()) }

// TestChannelRoundTrip: a channel reads back as it was written, with the
// organizations of its audience, and its settings, its state and its
// refused updates are written apart: the settings at their revision, the
// state without one.
func TestChannelRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	acme, beta := f.storedOrg(s, "Acme"), f.storedOrg(s, "Beta")
	now := domain.Instant(f.clock.Now())

	work := f.newChannel(s, "work-bot", func(in *domain.NewChannel) {
		in.Direction, in.Content, in.MinUrgency = domain.DirectionOutbound, domain.ContentFull, domain.UrgencyLow
		in.Grace = domain.Set(90 * time.Second)
		in.Quiet, in.TimeZone = domain.QuietHours{Start: 22 * 60, End: 7 * 60}, "Europe/Prague"
		in.Audience = domain.ChannelAudience{
			Kind: domain.AudienceOrganizations, Personal: true, Organizations: []domain.OrganizationID{beta, acme},
		}
	})
	home := f.newChannel(s, "home-bot")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.InsertChannel(ctx, work), tx.InsertChannel(ctx, home))
	}), qt.IsNil)

	got, err := readChannel(c, s, work.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(sameChannel(got.Channel, work), qt.IsTrue, qt.Commentf("%+v", got.Channel.Record()))
	c.Assert(got.State, qt.Equals, domain.NewChannelState())
	var list []application.StoredChannel
	c.Assert(s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		list, err = tx.Channels(ctx, ws)
		return err
	}), qt.IsNil)
	c.Assert(list, qt.HasLen, 2)
	c.Assert(sameChannel(list[0].Channel, home) && sameChannel(list[1].Channel, work), qt.IsTrue, qt.Commentf("by name"))

	// The state: a pairing, an offset, a lease and both healths.
	code, err := domain.NewPairingCode(bytes.NewReader(make([]byte, 10)))
	c.Assert(err, qt.IsNil)
	state := domain.NewChannelState()
	state.Pairing = state.Pairing.Begin(code, now)
	state.Offset = 7001
	state.Lease = domain.ChannelLease{Owner: "core 1", Until: now.Add(time.Minute)}
	state.Receive = state.Receive.OK(now)
	state.Send = state.Send.Failed(domain.FaultRateLimited, now, now.Add(30*time.Second))
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.SaveChannelState(ctx, ws, work.ID(), state)
	}), qt.IsNil)
	got, err = readChannel(c, s, work.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(got.State, qt.Equals, state)
	paired, ok := state.Pairing.Answer(code, domain.ChannelPeer{Conversation: "4001", Sender: "4001"}, now)
	c.Assert(ok, qt.IsTrue)
	state.Pairing, state.Lease, state.Send = paired, domain.ChannelLease{}, state.Send.OK(now)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.SaveChannelState(ctx, ws, work.ID(), state)
	}), qt.IsNil)
	got, err = readChannel(c, s, work.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(got.State, qt.Equals, state)
	c.Assert(sameChannel(got.Channel, work), qt.IsTrue, qt.Commentf("a new state leaves the settings and their revision"))

	// The settings, at their revision: a new name and another audience.
	next, _, err := work.Update(domain.ChannelPatch{
		Name: domain.Set("acme-bot"), Audience: domain.Set(domain.BoundAudience(acme)),
		Quiet: domain.Clear[domain.QuietHours](), TimeZone: domain.Clear[string](),
	}, now.Add(time.Hour), s.Info().Owner, zonesOf{})
	c.Assert(err, qt.IsNil)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateChannel(ctx, next, 7) })
	c.Assert(errors.Is(err, application.ErrRevisionConflict), qt.IsTrue)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateChannel(ctx, next, 1) }), qt.IsNil)
	got, err = readChannel(c, s, work.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(sameChannel(got.Channel, next), qt.IsTrue, qt.Commentf("%+v", got.Channel.Record()))
	c.Assert(got.State, qt.Equals, state, qt.Commentf("new settings leave the state"))
	c.Assert(column[string](c, f.raw(), `SELECT organization_id FROM channel_organizations`), qt.DeepEquals, []string{acme.String()})

	// Refused updates are counted by reason.
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(
			tx.CountChannelRefusal(ctx, ws, work.ID(), domain.RefusalUnpaired, now.Add(time.Minute)),
			tx.CountChannelRefusal(ctx, ws, work.ID(), domain.RefusalUnpaired, now),
			tx.CountChannelRefusal(ctx, ws, work.ID(), domain.RefusalSpoofed, now),
		)
	}), qt.IsNil)
	var refusals []application.RefusalCount
	c.Assert(s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		refusals, err = tx.ChannelRefusals(ctx, ws, work.ID())
		return err
	}), qt.IsNil)
	c.Assert(refusals, qt.DeepEquals, []application.RefusalCount{
		{Reason: domain.RefusalSpoofed, Count: 1, FirstAt: now, LastAt: now},
		{Reason: domain.RefusalUnpaired, Count: 2, FirstAt: now.Add(time.Minute), LastAt: now.Add(time.Minute)},
	}, qt.Commentf("the last time is the latest, also when the counts arrive out of order"))

	// Removal takes the state, the organizations and the counts along.
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.DeleteChannel(ctx, ws, work.ID(), 1) })
	c.Assert(errors.Is(err, application.ErrRevisionConflict), qt.IsTrue)
	_, err = readChannel(c, s, work.ID())
	c.Assert(err, qt.IsNil, qt.Commentf("a refused removal rolls back"))
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.DeleteChannel(ctx, ws, work.ID(), 2) }), qt.IsNil)
	_, err = readChannel(c, s, work.ID())
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue)
	for _, table := range []string{"channel_states", "channel_organizations", "channel_refusals"} {
		c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM `+table+` WHERE channel_id = ?`, work.ID().String()), qt.DeepEquals, []int{0},
			qt.Commentf("%s", table))
	}
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM channels`), qt.DeepEquals, []int{1})
}

func TestChannelStoreRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	work := f.newChannel(s, "work-bot")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, work) }), qt.IsNil)

	sameName := f.newChannel(s, "work-bot")
	err := write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, sameName) })
	c.Assert(errors.Is(err, application.ErrDuplicate), qt.IsTrue, qt.Commentf("a name the workspace has: %v", err))
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, work) })
	c.Assert(errors.Is(err, application.ErrDuplicate), qt.IsTrue, qt.Commentf("an ID that is taken: %v", err))

	home := f.newChannel(s, "home-bot")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, home) }), qt.IsNil)
	renamed, _, err := home.Update(domain.ChannelPatch{Name: domain.Set("work-bot")}, f.clock.Now(), s.Info().Owner, zonesOf{})
	c.Assert(err, qt.IsNil)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateChannel(ctx, renamed, 1) })
	c.Assert(errors.Is(err, application.ErrDuplicate), qt.IsTrue, qt.Commentf("a rename to a taken name: %v", err))

	unknown := f.channelID()
	err = write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.SaveChannelState(ctx, ws, unknown, domain.NewChannelState())
	})
	c.Assert(errors.Is(err, application.ErrNotFound), qt.IsTrue)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.CountChannelRefusal(ctx, ws, unknown, domain.RefusalUnpaired, f.clock.Now())
	})
	c.Assert(err, qt.IsNotNil, qt.Commentf("a count needs its channel"))

	// An audience may only name an organization the workspace has.
	orphan := f.newChannel(s, "orphan-bot", func(in *domain.NewChannel) { in.Audience = domain.BoundAudience(f.orgID()) })
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, orphan) })
	c.Assert(err, qt.IsNotNil)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM channels`), qt.DeepEquals, []int{2}, qt.Commentf("the insert rolled back"))

	// What the schema itself refuses, whoever writes.
	for _, tc := range []struct{ name, query string }{
		{"a name that is no slug", `UPDATE channels SET name = 'Work Bot'`},
		{"a name with an edge hyphen", `UPDATE channels SET name = '-bot' WHERE name = 'home-bot'`},
		{"an unknown direction", `UPDATE channels SET direction = 'sideways'`},
		{"an unknown content level", `UPDATE channels SET content_level = 'all'`},
		{"a grace past a day", `UPDATE channels SET grace_seconds = 86401`},
		{"quiet hours without a zone", `UPDATE channels SET quiet_start = 60, quiet_end = 120`},
		{"quiet hours of no length", `UPDATE channels SET quiet_start = 60, quiet_end = 60, time_zone = 'UTC'`},
		{"a personal flag on a personal audience", `UPDATE channels SET audience_personal = 1`},
		{"a pending pairing without a hash", `UPDATE channel_states SET pairing_status = 'pending', pairing_expires_at = 'x'`},
		{"a peer without a pairing", `UPDATE channel_states SET peer_conversation = '4001', peer_sender = '4001'`},
		{"a lease without an end", `UPDATE channel_states SET lease_owner = 'core'`},
		{"a fault without a count", `UPDATE channel_states SET send_fault = 'blocked', send_fault_at = 'x'`},
		{"a negative offset", `UPDATE channel_states SET update_offset = -1`},
		{"a count of zero", `INSERT INTO channel_refusals VALUES ('` + ws.String() + `', '` + work.ID().String() + `', 'stale', 0, 'x', 'x')`},
	} {
		_, err := f.raw().ExecContext(bounded(c), tc.query)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%s", tc.name))
	}
}

// TestChannelRecordsTheDomainRefuses: a row that passes the schema but
// not the domain is reported as a corrupt store when it is read, and when
// the store opens.
func TestChannelRecordsTheDomainRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, query string }{
		{"an unknown kind", `UPDATE channels SET kind = 'pager'`},
		{"a bound audience without its organization", `UPDATE channels SET audience = 'bound'`},
		{"an unknown fault", `UPDATE channel_states SET send_fault = 'tired', send_failures = 1, send_fault_at = '2026-11-26T08:00:00.000000Z'`},
		{"a time that does not parse", `UPDATE channels SET updated_at = 'soon'`},
		{"an unknown pairing status in a hash", `UPDATE channel_states SET pairing_status = 'pending', pairing_expires_at = 'soon',
			pairing_code_hash = '` + strings.Repeat("ab", 32) + `'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			work := f.newChannel(s, "work-bot")
			c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertChannel(ctx, work) }), qt.IsNil)
			f.exec(tc.query)
			_, err := readChannel(c, s, work.ID())
			assertCorrupt(c, err)
			err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
				_, listErr := tx.Channels(ctx, s.Info().Workspace)
				return listErr
			})
			assertCorrupt(c, err)
		})
	}
}

// TestExportLeavesOutThePairingCode: an export holds the channel tables
// without the hash of an open pairing code, and nothing in it is the code.
// A channel's token and reference key are in the secret store alone, so
// no table has a column for them.
func TestExportLeavesOutThePairingCode(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.channelService(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace
	acme := f.storedOrg(s, "Acme")
	res, err := svc.AddChannel(bounded(c), owner, application.AddChannel{
		Workspace: ws, Key: f.key(), Name: "work-bot", Kind: domain.ChannelTelegram, Audience: domain.BoundAudience(acme),
	})
	c.Assert(err, qt.IsNil)
	added, ok := res.Entity.(application.ChannelEntity)
	c.Assert(ok, qt.IsTrue)
	id := added.Channel.ID()
	started, err := svc.PairChannel(bounded(c), owner, application.PairChannel{Workspace: ws, ID: id})
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.CountChannelRefusal(ctx, ws, id, domain.RefusalUnpaired, f.clock.Now())
	}), qt.IsNil)
	hash := column[string](c, f.raw(), `SELECT pairing_code_hash FROM channel_states`)[0]
	c.Assert(hash, qt.Equals, started.Code.Hash().String(), qt.Commentf("the store keeps the hash of the open challenge"))

	var buf bytes.Buffer
	m, err := s.Export(bounded(c), &buf)
	c.Assert(err, qt.IsNil)
	for _, secret := range []string{hash, started.Code.Reveal()} {
		c.Assert(buf.String(), qt.Not(qt.Contains), secret)
	}
	var doc exportDoc
	c.Assert(json.Unmarshal(buf.Bytes(), &doc), qt.IsNil)
	rows := map[string]int{}
	for _, table := range doc.Tables {
		rows[table.Name] = len(table.Rows)
		var cols []string
		c.Assert(json.Unmarshal(table.Columns, &cols), qt.IsNil)
		if !strings.HasPrefix(table.Name, "channel") {
			continue
		}
		for _, col := range cols {
			c.Assert(strings.Contains(col, "hash") || strings.Contains(col, "token") || strings.Contains(col, "secret") ||
				strings.Contains(col, "key"), qt.IsFalse, qt.Commentf("%s.%s", table.Name, col))
		}
	}
	for _, table := range []string{"channels", "channel_states", "channel_organizations", "channel_refusals"} {
		c.Assert(rows[table], qt.Equals, 1, qt.Commentf("%s", table))
		c.Assert(m.Tables[table].Rows, qt.Equals, 1, qt.Commentf("%s", table))
	}
}

// TestRestoreUnpairsChannels: a restore that goes live unpairs every
// channel of the backup, paired or waiting for its code, ends every
// consumer lease and names the channels, since the backup holds the peer
// of its time; the settings stay. A check of a backup changes nothing.
func TestRestoreUnpairsChannels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	now := domain.Instant(f.clock.Now())
	code, err := domain.NewPairingCode(bytes.NewReader(make([]byte, 10)))
	c.Assert(err, qt.IsNil)
	states := map[string]domain.ChannelState{}
	for _, name := range []string{"paired-bot", "pending-bot", "idle-bot"} {
		ch := f.newChannel(s, name)
		st := domain.NewChannelState()
		switch name {
		case "paired-bot":
			st.Pairing, _ = st.Pairing.Begin(code, now).Answer(code, domain.ChannelPeer{Conversation: "4001", Sender: "4001"}, now)
			st.Offset, st.Lease = 12, domain.ChannelLease{Owner: "core 1", Until: now.Add(time.Minute)}
		case "pending-bot":
			st.Pairing = st.Pairing.Begin(code, now)
		}
		states[name] = st
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
			return errors.Join(tx.InsertChannel(ctx, ch), tx.SaveChannelState(ctx, ws, ch.ID(), st))
		}), qt.IsNil)
	}
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	before, _ := export(c, s)
	c.Assert(s.Close(), qt.IsNil)

	verified, err := sqlite.VerifyRestore(bounded(t), backup, c.TempDir(), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(verified.Tables["channel_states"], qt.Equals, before.Manifest.Tables["channel_states"],
		qt.Commentf("a check of the backup unpairs nothing"))

	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Unpaired, qt.DeepEquals, []string{"paired-bot", "pending-bot"})
	c.Assert(column[string](c, f.raw(), `SELECT c.name || ' ' || s.pairing_status || ' ' || s.pairing_generation || ' ' || s.update_offset
		|| ' ' || ifnull(s.peer_conversation, '-') || ifnull(s.pairing_code_hash, '-') || ifnull(s.lease_owner, '-')
		FROM channels c JOIN channel_states s ON s.channel_id = c.id ORDER BY c.name`), qt.DeepEquals, []string{
		"idle-bot unpaired 0 0 ---", "paired-bot unpaired 3 12 ---", "pending-bot unpaired 2 0 ---",
	}, qt.Commentf("the pairing generation grows, so a reference made under the old pairing is refused; the offset stays"))
	c.Assert(r.Manifest.Tables["channels"], qt.Equals, before.Manifest.Tables["channels"], qt.Commentf("the settings stay"))

	again, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Unpaired, qt.DeepEquals, r.Unpaired, qt.Commentf("the backup still holds its pairings"))
}

// TestChannelIsTheClientOfItsCommands: a task captured through a channel
// is stored with the channel as its client, by kind, ID and name, in the
// audit record, the creation edge and the override of the organization a
// bound channel assigned; and the schema refuses a kind that is not in
// client_kinds, and an ID that does not go with its kind.
func TestChannelIsTheClientOfItsCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.channelService(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace
	acme := f.storedOrg(s, "Acme")
	res, err := svc.AddChannel(bounded(c), owner, application.AddChannel{
		Workspace: ws, Key: f.key(), Name: "acme-bot", Kind: domain.ChannelTelegram, Audience: domain.BoundAudience(acme),
	})
	c.Assert(err, qt.IsNil)
	added, ok := res.Entity.(application.ChannelEntity)
	c.Assert(ok, qt.IsTrue)
	id := added.Channel.ID()
	started, err := svc.PairChannel(bounded(c), owner, application.PairChannel{Workspace: ws, ID: id})
	c.Assert(err, qt.IsNil)
	peer := domain.ChannelPeer{Conversation: "4001", Sender: "4001"}
	paired, err := svc.ReceiveChannelUpdate(bounded(c), application.ChannelInbound{Workspace: ws, Channel: id, Update: domain.ChannelUpdate{
		ID: 1, Kind: domain.UpdatePairing, Peer: peer, Private: true, Code: started.Code.Reveal(),
	}})
	c.Assert(err, qt.IsNil)
	c.Assert(paired.Refusal, qt.Equals, domain.UpdateRefusal(""))
	got, err := svc.ReceiveChannelUpdate(bounded(c), application.ChannelInbound{Workspace: ws, Channel: id, Update: domain.ChannelUpdate{
		ID: 2, Kind: domain.UpdateMessage, Peer: peer, Private: true, SentAt: f.clock.Now(), Text: "Review the Acme contract",
	}})
	c.Assert(err, qt.IsNil)
	c.Assert(got.Reply.Text(), qt.Equals, "Added: Review the Acme contract")

	want := "channel " + id.String() + " acme-bot"
	for _, q := range []string{
		`SELECT client_kind || ' ' || client_id || ' ' || client_name FROM audit_records WHERE command_type = 'tasks.create'`,
		`SELECT client_kind || ' ' || client_id || ' ' || client_name FROM audit_records WHERE command_type = 'channels.paired'`,
		`SELECT client_kind || ' ' || client_id || ' ' || client_name FROM provenance_edges`,
		`SELECT client_kind || ' ' || client_id || ' ' || client_name FROM field_overrides WHERE field = 'organization'`,
	} {
		c.Assert(column[string](c, f.raw(), q), qt.DeepEquals, []string{want}, qt.Commentf("%s", q))
	}
	c.Assert(column[string](c, f.raw(), `SELECT kind || ' ' || identified FROM client_kinds ORDER BY kind`), qt.DeepEquals,
		[]string{"channel 1", "local 0", "mcp_client 1", "system 0"})
	// Every record reads back through the domain, as on the next open.
	c.Assert(s.Close(), qt.IsNil)
	again, err := sqlite.Open(bounded(c), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(again.Close(), qt.IsNil)

	// The foreign key on the kind and whether it has an ID, on a
	// connection that enforces foreign keys as the store's do.
	conn, err := f.raw().Conn(bounded(c))
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(conn.Close(), qt.IsNil) }()
	_, err = conn.ExecContext(bounded(c), `PRAGMA foreign_keys = ON`)
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct{ name, query string }{
		{"a kind that is no row of client_kinds", `UPDATE field_overrides SET client_kind = 'robot'`},
		{"a local program with a client ID", `UPDATE field_overrides SET client_kind = 'local'`},
		{"a channel without its ID", `UPDATE field_overrides SET client_id = NULL`},
		{"a client ID without a name", `UPDATE field_overrides SET client_name = NULL`},
	} {
		_, execErr := conn.ExecContext(bounded(c), tc.query)
		c.Assert(execErr, qt.IsNotNil, qt.Commentf("%s", tc.name))
	}
	_, err = conn.ExecContext(bounded(c), `UPDATE field_overrides SET client_kind = 'mcp_client'`)
	c.Assert(err, qt.IsNil, qt.Commentf("another kind that has an ID passes"))
}
