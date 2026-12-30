package local_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic channel identifiers. The token is a word, not shaped like any
// provider's token.
const (
	chanA     = "eeeeeeee-0000-4000-8000-000000000001"
	chanToken = "synthetic-token"
)

// trace records, in order, what a channels method asked of the command
// layer and of the secret store.
type trace struct {
	mu     sync.Mutex
	events []string
}

func (t *trace) add(event string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, event)
}

func (t *trace) take() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.events
	t.events = nil
	return out
}

// fakeChannels is a programmable channel service. Every call is traced by
// its name; the commands and the actors are kept. The answers are set
// before a request is sent.
type fakeChannels struct {
	trace *trace

	mu       sync.Mutex
	commands []any
	actors   []application.Actor

	res     application.MutationResult
	err     error
	entity  application.ChannelEntity
	getErr  error
	list    []application.ChannelEntity
	started application.PairingStarted
	plan    application.ChannelTestDelivery
}

func (f *fakeChannels) record(event string, a application.Actor, cmd any) {
	f.trace.add(event)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands, f.actors = append(f.commands, cmd), append(f.actors, a)
}

func (f *fakeChannels) last() any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commands[len(f.commands)-1]
}

func (f *fakeChannels) set(fn func(f *fakeChannels)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeChannels) answer() (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.res, f.err
}

func (f *fakeChannels) AddChannel(_ context.Context, a application.Actor, cmd application.AddChannel) (application.MutationResult, error) {
	f.record("add", a, cmd)
	return f.answer()
}

func (f *fakeChannels) UpdateChannel(
	_ context.Context, a application.Actor, cmd application.UpdateChannel,
) (application.MutationResult, error) {
	f.record("update", a, cmd)
	return f.answer()
}

func (f *fakeChannels) PauseChannel(
	_ context.Context, a application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.record("pause", a, cmd)
	return f.answer()
}

func (f *fakeChannels) ResumeChannel(
	_ context.Context, a application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.record("resume", a, cmd)
	return f.answer()
}

func (f *fakeChannels) RemoveChannel(
	_ context.Context, a application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.record("remove", a, cmd)
	return f.answer()
}

func (f *fakeChannels) UnpairChannel(
	_ context.Context, a application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.record("unpair", a, cmd)
	return f.answer()
}

func (f *fakeChannels) PairChannel(
	_ context.Context, a application.Actor, cmd application.PairChannel,
) (application.PairingStarted, error) {
	f.record("pair", a, cmd)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started, f.err
}

func (f *fakeChannels) ListChannels(_ context.Context, a application.Actor, ws domain.WorkspaceID) ([]application.ChannelEntity, error) {
	f.record("list", a, ws)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.list, f.getErr
}

func (f *fakeChannels) GetChannel(
	_ context.Context, a application.Actor, _ domain.WorkspaceID, id domain.ChannelID,
) (application.ChannelEntity, error) {
	f.record("get", a, id)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entity, f.getErr
}

// fakeSecrets is the secret side of the channels methods. It traces each
// call, a stored token included, and fails with err when that is set.
type fakeSecrets struct {
	trace *trace

	mu    sync.Mutex
	err   error
	who   channels.Identity
	fault error
}

func (s *fakeSecrets) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// faulty makes Test fail with err.
func (s *fakeSecrets) faulty(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = err
}

func (s *fakeSecrets) StoreSecrets(_ context.Context, kind domain.ChannelKind, id domain.ChannelID, token []byte) error {
	s.trace.add("store " + string(kind) + " " + id.String() + " " + string(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *fakeSecrets) RemoveSecrets(_ context.Context, kind domain.ChannelKind, id domain.ChannelID) error {
	s.trace.add("unstore " + string(kind) + " " + id.String())
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *fakeSecrets) Test(_ context.Context, kind domain.ChannelKind, id domain.ChannelID) (channels.Identity, error) {
	s.trace.add("test " + string(kind) + " " + id.String())
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.who, s.fault
}

func (f *fakeChannels) PlanChannelTest(
	_ context.Context, actor application.Actor, _ domain.WorkspaceID, _ domain.ChannelID,
	expected domain.Revision, generation int64,
) (application.ChannelTestDelivery, error) {
	f.record("plan-test", actor, [2]int64{int64(expected), generation})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.plan, f.getErr
}

func (s *fakeSecrets) DeliverTest(_ context.Context, delivery application.ChannelTestDelivery) error {
	s.trace.add("deliver " + delivery.ChannelID.String())
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fault
}

// errStore is the failure of a secret store as the channel runner
// reports it.
var errStore = fmtErr("store the token of the channel: the secret store is not available", channels.ErrSecretUnavailable)

// channelEntity returns the channel work-bot with ID chanA at revision 1,
// unpaired.
func channelEntity(c *qt.C) application.ChannelEntity {
	c.Helper()
	ch, err := domain.CreateChannel(domain.NewChannel{
		ID: mustParse(c, chanA, domain.ParseChannelID), WorkspaceID: mustParse(c, wsID, domain.ParseWorkspaceID),
		Name: "work-bot", Kind: domain.ChannelTelegram, At: at, By: owner(c).Principal,
	}, tz.Database{})
	c.Assert(err, qt.IsNil)
	return application.ChannelEntity{Channel: ch, State: domain.NewChannelState()}
}

// channelsSetup is a server with a fake channel service and a fake secret
// side, sharing one trace.
type channelsSetup struct {
	svc     *fakeChannels
	secrets *fakeSecrets
	trace   *trace
	logs    *logRecorder
	fake    *fakeService
	server  *local.Server
}

func newChannels(c *qt.C) *channelsSetup {
	c.Helper()
	return newChannelsWith(c, func(*local.Config) {})
}

// newChannelsWith is newChannels with the configuration changed by
// adjust.
func newChannelsWith(c *qt.C, adjust func(*local.Config)) *channelsSetup {
	c.Helper()
	tr := &trace{}
	e := channelEntity(c)
	s := &channelsSetup{
		svc: &fakeChannels{trace: tr, entity: e, res: application.MutationResult{
			Outcome: application.OutcomeApplied, CommandType: application.CommandAddChannel, CommitSeq: 7, Entity: e,
			Affected: []application.Affected{{Kind: application.KindChannel, ID: chanA, Revision: 1}},
		}},
		secrets: &fakeSecrets{trace: tr}, trace: tr, logs: &logRecorder{}, fake: newFake(c),
	}
	s.fake.ChannelService = s.svc
	s.server = newServerWith(c, s.fake, func(cfg *local.Config) {
		cfg.Logger, cfg.ChannelSecrets = s.logs.logger(), s.secrets
		adjust(cfg)
	})
	return s
}

func (s *channelsSetup) peer(c *qt.C) *peer {
	c.Helper()
	p := connect(c, s.server)
	p.hello()
	return p
}

// cmpChannel compares the channel commands, whose patches and IDs keep
// their fields unexported.
var cmpChannel = cmp.Options{
	cmpDomain,
	cmpopts.EquateComparable(domain.ChannelID{}, domain.Patch[string]{}, domain.Patch[time.Duration]{},
		domain.Patch[domain.ChannelDirection]{}, domain.Patch[domain.ContentLevel]{}, domain.Patch[domain.Urgency]{},
		domain.Patch[domain.DigestCadence]{},
		domain.Patch[domain.QuietHours]{}),
	cmp.AllowUnexported(domain.Patch[domain.ChannelAudience]{}),
}

const (
	chanBase   = `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	chanChange = chanBase + `,"id":"` + chanA + `","expected_revision":3`
	chanRef    = `{"workspace_id":"` + wsID + `","id":"` + chanA + `"}`
)

// TestChannelMethodsPassTheirCommands sends each channels mutation with
// members absent, null and set, and checks the command each becomes. No
// command holds the token.
func TestChannelMethodsPassTheirCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, key := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey)
	id, org := mustParse(c, chanA, domain.ParseChannelID), mustParse(c, orgA, domain.ParseOrganizationID)
	change := application.ChangeChannel{Workspace: ws, Key: key, ID: id, ExpectedRevision: 3}
	tests := []struct {
		name   string
		method string
		params string
		want   any
	}{
		{
			"add with the defaults", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"name":"home","kind":"telegram","token":"` + chanToken + `"}`,
			application.AddChannel{Workspace: ws, Key: key, Name: "home", Kind: domain.ChannelTelegram},
		},
		{
			"add with every setting", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"id":"` + chanA + `","name":"work-bot","kind":"telegram","direction":"outbound","content_level":"generic",` +
				`"digest_cadence":"daily","min_urgency":"high","grace_seconds":0,` +
				`"quiet_hours":{"start":"22:00","end":"07:05"},"time_zone":"Europe/Prague",` +
				`"audience":{"kind":"organizations","personal":true,"organizations":["` + orgA + `"]},"token":"` + chanToken + `"}`,
			application.AddChannel{
				Workspace: ws, Key: key, ID: id, Name: "work-bot", Kind: domain.ChannelTelegram, Direction: domain.DirectionOutbound,
				Digest: "daily", Content: domain.ContentGeneric, MinUrgency: domain.UrgencyHigh, Grace: domain.Set(time.Duration(0)),
				Quiet: domain.QuietHours{Start: 22 * 60, End: 7*60 + 5}, TimeZone: "Europe/Prague",
				Audience: domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: true, Organizations: []domain.OrganizationID{org}},
			},
		},
		{
			// The domain refuses a grace above a day; one that a duration
			// cannot hold reaches it as a day and a second.
			"add with a grace beyond any duration", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"name":"home","kind":"telegram","grace_seconds":9223372036854775807,"token":"` + chanToken + `"}`,
			application.AddChannel{
				Workspace: ws, Key: key, Name: "home", Kind: domain.ChannelTelegram, Grace: domain.Set(24*time.Hour + time.Second),
			},
		},
		{
			"update of nothing", ipc.MethodChannelsUpdate, `{` + chanChange + `}`,
			application.UpdateChannel{Workspace: ws, Key: key, ID: id, ExpectedRevision: 3},
		},
		{
			"update of every setting", ipc.MethodChannelsUpdate,
			`{` + chanChange + `,"name":"work","direction":"inbound","content_level":"full","digest_cadence":"hourly",` +
				`"min_urgency":"normal","grace_seconds":600,` +
				`"quiet_hours":{"start":"23:30","end":"06:15"},"time_zone":"Europe/Prague","audience":{"kind":"bound","organizations":["` +
				orgA + `"]}}`,
			application.UpdateChannel{Workspace: ws, Key: key, ID: id, ExpectedRevision: 3, Patch: domain.ChannelPatch{
				Name: domain.Set("work"), Direction: domain.Set(domain.DirectionInbound), Content: domain.Set(domain.ContentFull),
				Digest: domain.Set(domain.DigestCadence("hourly")), MinUrgency: domain.Set(domain.UrgencyNormal), Grace: domain.Set(10 * time.Minute),
				Quiet:    domain.Set(domain.QuietHours{Start: 23*60 + 30, End: 6*60 + 15}),
				TimeZone: domain.Set("Europe/Prague"), Audience: domain.Set(domain.BoundAudience(org)),
			}},
		},
		{
			// Null removes the quiet hours and the zone; the domain
			// refuses a null name with its field.
			"update with null members", ipc.MethodChannelsUpdate,
			`{` + chanChange + `,"name":null,"quiet_hours":null,"time_zone":null,"audience":null}`,
			application.UpdateChannel{Workspace: ws, Key: key, ID: id, ExpectedRevision: 3, Patch: domain.ChannelPatch{
				Name: domain.Clear[string](), Quiet: domain.Clear[domain.QuietHours](), TimeZone: domain.Clear[string](),
				Audience: domain.Clear[domain.ChannelAudience](),
			}},
		},
		{"pause", ipc.MethodChannelsPause, `{` + chanChange + `}`, change},
		{"resume", ipc.MethodChannelsResume, `{` + chanChange + `}`, change},
		{"unpair", ipc.MethodChannelsUnpair, `{` + chanChange + `}`, change},
	}
	events := map[string]string{
		ipc.MethodChannelsAdd: "add", ipc.MethodChannelsUpdate: "update", ipc.MethodChannelsPause: "pause",
		ipc.MethodChannelsResume: "resume", ipc.MethodChannelsUnpair: "unpair",
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			s := newChannels(c)
			res := result[ipc.MutationResult](c, s.peer(c).call(1, tc.method, jsontext.Value(tc.params)))
			c.Assert(s.svc.last(), qt.CmpEquals(cmpChannel), tc.want)
			c.Assert(s.trace.take()[0], qt.Equals, events[tc.method])
			c.Assert(res.Channel, qt.IsNotNil)
			c.Check(res.Channel.ID, qt.Equals, chanA)
			c.Check(res.Channel.Refusals, qt.IsNil, qt.Commentf("a command result leaves the refusals out"))
			c.Check(res.Affected, qt.DeepEquals, []ipc.Affected{{Kind: "channel", ID: chanA, Revision: 1}})
		})
	}
}

// TestChannelMethodsReportEveryInvalidMember: the transport refuses the
// members it parses, all at once, before the command layer or the secret
// store sees anything, and never quotes the token.
func TestChannelMethodsReportEveryInvalidMember(t *testing.T) {
	t.Parallel()
	// The protocol's limit is the secret store's.
	qt.New(t).Assert(ipc.MaxTokenLength, qt.Equals, channels.MaxSecretValue)
	long := strings.Repeat("x", ipc.MaxTokenLength+1)
	tests := []struct {
		name   string
		method string
		params string
		want   [][2]string
	}{
		{
			"add", ipc.MethodChannelsAdd,
			`{"workspace_id":"bogus","idempotency_key":"` + keyA + `","id":"bogus","name":"home","kind":"telegram",` +
				`"quiet_hours":{"start":"24:00","end":"7:00"},"audience":{"kind":"bound","organizations":["bogus"]},"token":""}`,
			[][2]string{
				{"workspace_id", "invalid_id"},
				{"id", "invalid_id"},
				{"quiet_hours.start", "invalid_value"},
				{"quiet_hours.end", "invalid_value"},
				{"audience.organizations", "invalid_id"},
				{"token", "required"},
			},
		},
		{
			"add with a line end in the token", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"name":"home","kind":"telegram","token":"` + chanToken + `\n"}`,
			[][2]string{{"token", "invalid_value"}},
		},
		{
			"add with a space in the token", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"name":"home","kind":"telegram","token":"synthetic token"}`,
			[][2]string{{"token", "invalid_value"}},
		},
		{
			"add with a token too long to store", ipc.MethodChannelsAdd,
			`{` + chanBase + `,"name":"home","kind":"telegram","token":"` + long + `"}`,
			[][2]string{{"token", "too_long"}},
		},
		{
			"set_token", ipc.MethodChannelsSetToken, `{"workspace_id":"` + wsID + `","id":"","token":"a\u007fb"}`,
			[][2]string{{"id", "required"}, {"token", "invalid_value"}},
		},
		{
			"update", ipc.MethodChannelsUpdate,
			`{"workspace_id":"` + wsID + `","idempotency_key":"bogus","id":"` + chanA + `","expected_revision":3,` +
				`"quiet_hours":{"start":"2200","end":"07:00"},"audience":{"kind":"organizations","organizations":["` + orgA + `","x"]}}`,
			[][2]string{{"idempotency_key", "invalid_id"}, {"quiet_hours.start", "invalid_value"}, {"audience.organizations", "invalid_id"}},
		},
		{"pause", ipc.MethodChannelsPause, `{` + chanBase + `,"id":"bogus","expected_revision":3}`, [][2]string{{"id", "invalid_id"}}},
		{"remove", ipc.MethodChannelsRemove, `{` + chanBase + `,"id":"","expected_revision":3}`, [][2]string{{"id", "required"}}},
		{"get", ipc.MethodChannelsGet, `{"workspace_id":"","id":"bogus"}`, [][2]string{{"workspace_id", "required"}, {"id", "invalid_id"}}},
		{"pair", ipc.MethodChannelsPair, `{"workspace_id":"` + wsID + `","id":"bogus"}`, [][2]string{{"id", "invalid_id"}}},
		{"test", ipc.MethodChannelsTest, `{"workspace_id":"` + wsID + `","id":""}`, [][2]string{{"id", "required"}}},
		{"list", ipc.MethodChannelsList, `{"workspace_id":"bogus"}`, [][2]string{{"workspace_id", "invalid_id"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			s := newChannels(c)
			r := s.peer(c).call(1, tc.method, jsontext.Value(tc.params))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			var got [][2]string
			for _, f := range r.Error.Data.Fields {
				got = append(got, [2]string{f.Field, f.Reason})
				c.Check(f.Message, qt.Not(qt.Contains), chanToken)
			}
			c.Assert(got, qt.DeepEquals, tc.want)
			c.Assert(r.Error.Message, qt.Not(qt.Contains), chanToken)
			c.Assert(s.trace.take(), qt.HasLen, 0, qt.Commentf("nothing reaches the command layer or the secret store"))
		})
	}
}

func TestChannelParamsAreStrict(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	p := s.peer(c)
	add := `{` + chanBase + `,"name":"home","kind":"telegram","token":"` + chanToken + `"`
	for i, tc := range []struct{ method, params string }{
		{ipc.MethodChannelsAdd, add + `,"paused":true}`},
		{ipc.MethodChannelsAdd, add + `,"quiet_hours":{"from":"22:00"}}`},
		{ipc.MethodChannelsAdd, add + `,"audience":{"kind":"bound","org":"x"}}`},
		{ipc.MethodChannelsUpdate, `{` + chanChange + `,"token":"` + chanToken + `"}`},
		{ipc.MethodChannelsUpdate, `{` + chanChange + `,"paused":true}`},
		{ipc.MethodChannelsPair, `{"workspace_id":"` + wsID + `","id":"` + chanA + `","code":"x"}`},
		{ipc.MethodChannelsSetToken, `{"workspace_id":"` + wsID + `","id":"` + chanA + `","token":7}`},
	} {
		r := p.call(i+1, tc.method, jsontext.Value(tc.params))
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s %s", tc.method, tc.params))
		c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidParams)
		c.Assert(r.Error.Message, qt.Not(qt.Contains), chanToken)
	}
	c.Assert(s.trace.take(), qt.HasLen, 0)
}

// TestChannelReads: the list and the single read carry the settings, the
// pairing without its code hash, the health of both directions and the
// refused updates; pairing answers with the code.
func TestChannelReads(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	e := channelEntity(c)
	pin, err := domain.NewPairingCode(strings.NewReader("0123456789"))
	c.Assert(err, qt.IsNil)
	pending := e
	pending.State.Pairing = e.State.Pairing.Begin(pin, at)
	pending.State.Send = domain.ChannelHealth{}.Failed(domain.FaultBlocked, at, at.Add(time.Minute))
	pending.Refusals = []application.RefusalCount{{Reason: domain.RefusalUnpaired, Count: 4, FirstAt: at, LastAt: at.Add(time.Hour)}}
	s.svc.set(func(f *fakeChannels) {
		f.list, f.entity = []application.ChannelEntity{e, pending}, pending
		f.started = application.PairingStarted{Channel: pending, Code: pin, ExpiresAt: pending.State.Pairing.ExpiresAt, CommitSeq: 9}
	})
	p := s.peer(c)

	r := p.call(1, ipc.MethodChannelsList, jsontext.Value(`{"workspace_id":"`+wsID+`"}`))
	list := result[ipc.ListChannelsResult](c, r)
	c.Assert(list.Channels, qt.HasLen, 2)
	c.Assert(list.Channels[0].Refusals, qt.DeepEquals, []ipc.ChannelRefusal{}, qt.Commentf("a read lists the refusals, also none"))
	c.Assert(list.Channels[0].Pairing, qt.Equals, ipc.ChannelPairing{Status: "unpaired"})
	want := ipc.ChannelReadOf(pending)
	c.Assert(list.Channels[1], qt.DeepEquals, want)
	c.Assert(want.Pairing, qt.Equals, ipc.ChannelPairing{Status: "pending", ExpiresAt: at.Add(domain.PairingTTL), Generation: 1})
	c.Assert(want.Send, qt.Equals, ipc.ChannelHealth{LastFaultAt: at, Fault: "blocked", Failures: 1, RetryAt: at.Add(time.Minute)})
	c.Assert(want.Refusals, qt.DeepEquals, []ipc.ChannelRefusal{{Reason: "unpaired", Count: 4, FirstAt: at, LastAt: at.Add(time.Hour)}})
	for _, secret := range []string{pin.Reveal(), pin.Hash().String()} {
		c.Assert(string(r.Result), qt.Not(qt.Contains), secret)
	}

	r = p.call(2, ipc.MethodChannelsGet, jsontext.Value(chanRef))
	c.Assert(result[ipc.Channel](c, r), qt.DeepEquals, want)
	c.Assert(string(r.Result), qt.Not(qt.Contains), pin.Reveal())
	c.Assert(s.svc.last(), qt.CmpEquals(cmpChannel), mustParse(c, chanA, domain.ParseChannelID))

	paired := result[ipc.PairChannelResult](c, p.call(3, ipc.MethodChannelsPair, jsontext.Value(chanRef)))
	c.Assert(paired.Code, qt.Equals, pin.Reveal())
	c.Assert(paired.ExpiresAt, qt.Equals, at.Add(domain.PairingTTL))
	c.Assert(paired.CommitSeq, qt.Equals, int64(9))
	c.Assert(paired.Channel.Pairing.Status, qt.Equals, ipc.PairingStatus("pending"))
	c.Assert(s.svc.last(), qt.CmpEquals(cmpChannel), application.PairChannel{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), ID: mustParse(c, chanA, domain.ParseChannelID),
	})
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"list", "get", "pair"})
}

// TestChannelAddStoresTheTokenAfterTheChannel: the channel is created
// first and its token stored under its ID second; neither the command nor
// the answer holds the token.
func TestChannelAddStoresTheTokenAfterTheChannel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	add := `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":"` + chanToken + `"}`

	r := s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add))
	res := result[ipc.MutationResult](c, r)
	c.Assert(res.Channel.Name, qt.Equals, "work-bot")
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "store telegram " + chanA + " " + chanToken})
	c.Assert(string(r.Result), qt.Not(qt.Contains), chanToken)
}

// TestChannelAddWhenTheStoreFails: the channel exists without its token,
// and the answer says so and how to go on. The same request again replays
// the receipt, finds the channel and stores the token.
func TestChannelAddWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	s.secrets.fail(errStore)
	add := `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":"` + chanToken + `"}`
	p := s.peer(c)

	r := p.call(1, ipc.MethodChannelsAdd, jsontext.Value(add))
	c.Assert(code(c, r), qt.Equals, ipc.CodeSecretUnavailable)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCCommandFailed)
	c.Assert(r.Error.Data.Retryable, qt.IsTrue)
	c.Assert(r.Error.Message, qt.Equals, "the channel work-bot ("+chanA+") exists, and its token is not stored: the secret store "+
		"is not available; send channels.set_token with the token (taskline channel set-token), or repeat channels.add with the "+
		"same idempotency_key")
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "store telegram " + chanA + " " + chanToken})
	logged := s.logs.find("channel secret store call failed")
	c.Assert(logged, qt.HasLen, 1)
	c.Assert(logged[0].Attrs["method"], qt.Equals, ipc.MethodChannelsAdd)
	c.Assert(logged[0].Attrs["request_id"], qt.Equals, r.Error.Data.RequestID)
	c.Assert(logged[0].Attrs["error"], qt.Equals, errStore.Error())

	// The replay's stored result was pruned: the receipt still names the
	// channel, which is read to learn its kind.
	s.secrets.fail(nil)
	s.svc.set(func(f *fakeChannels) {
		f.res = application.MutationResult{
			Outcome: application.OutcomeAlreadyApplied, Replayed: true, CommandType: application.CommandAddChannel, CommitSeq: 7,
			Affected: []application.Affected{{Kind: application.KindChannel, ID: chanA, Revision: 1}},
		}
	})
	res := result[ipc.MutationResult](c, p.call(2, ipc.MethodChannelsAdd, jsontext.Value(add)))
	c.Assert(res.Outcome, qt.Equals, ipc.Outcome("already_applied"))
	c.Assert(res.Channel, qt.IsNil)
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "get", "store telegram " + chanA + " " + chanToken})
}

// TestChannelAddReplays: a replay stores the token only for a channel
// that still exists, so no secret is left for a channel removed since.
func TestChannelAddReplays(t *testing.T) {
	t.Parallel()
	add := `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":"` + chanToken + `"}`
	replayed := func(c *qt.C) application.MutationResult {
		return application.MutationResult{
			Outcome: application.OutcomeApplied, Replayed: true, CommandType: application.CommandAddChannel, CommitSeq: 7,
			Entity:   channelEntity(c),
			Affected: []application.Affected{{Kind: application.KindChannel, ID: chanA, Revision: 1}},
		}
	}
	gone := fmtErr("the channel does not exist", application.ErrNotFound)

	t.Run("the channel exists", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) { f.res = replayed(c) })
		res := result[ipc.MutationResult](c, s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add)))
		c.Assert(res.Replayed, qt.IsTrue)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "get", "store telegram " + chanA + " " + chanToken})
	})
	t.Run("the channel was removed since", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) { f.res, f.getErr = replayed(c), gone })
		res := result[ipc.MutationResult](c, s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add)))
		c.Assert(res.Replayed, qt.IsTrue)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "get"})
	})
	t.Run("the receipt names no channel", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) {
			f.res = application.MutationResult{Outcome: application.OutcomeAlreadyApplied, Replayed: true}
		})
		result[ipc.MutationResult](c, s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add)))
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"add"})
	})
	t.Run("the read fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) { f.res, f.getErr = replayed(c), errors.New("disk I/O error") })
		r := s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add))
		c.Assert(code(c, r), qt.Equals, ipc.CodeInternal)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"add", "get"})
	})
	t.Run("the command fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) {
			f.err = domain.Invalid("name", domain.ReasonDuplicate, "another channel is named work-bot")
		})
		r := s.peer(c).call(1, ipc.MethodChannelsAdd, jsontext.Value(add))
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"add"}, qt.Commentf("no token is stored for a channel that was not created"))
	})
}

// TestChannelSetToken: reading the channel checks the caller and gives
// the kind, and only then is the token stored.
func TestChannelSetToken(t *testing.T) {
	t.Parallel()
	set := `{"workspace_id":"` + wsID + `","id":"` + chanA + `","token":"` + chanToken + `"}`

	t.Run("stored", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		r := s.peer(c).call(1, ipc.MethodChannelsSetToken, jsontext.Value(set))
		c.Assert(result[ipc.SetChannelTokenResult](c, r).Channel.ID, qt.Equals, chanA)
		c.Assert(string(r.Result), qt.Not(qt.Contains), chanToken)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", "store telegram " + chanA + " " + chanToken})
	})
	for _, tc := range []struct {
		name string
		err  error
		code ipc.Code
	}{
		{"forbidden", fmtErr("the client lacks the admin scope", application.ErrForbidden), ipc.CodeForbidden},
		{"no such channel", fmtErr("the channel does not exist", application.ErrNotFound), ipc.CodeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			s := newChannels(c)
			s.svc.set(func(f *fakeChannels) { f.getErr = tc.err })
			r := s.peer(c).call(1, ipc.MethodChannelsSetToken, jsontext.Value(set))
			c.Assert(code(c, r), qt.Equals, tc.code)
			c.Assert(s.trace.take(), qt.DeepEquals, []string{"get"}, qt.Commentf("no token is stored"))
		})
	}
	t.Run("the store fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.secrets.fail(errStore)
		r := s.peer(c).call(1, ipc.MethodChannelsSetToken, jsontext.Value(set))
		c.Assert(code(c, r), qt.Equals, ipc.CodeSecretUnavailable)
		c.Assert(r.Error.Data.Retryable, qt.IsTrue)
		c.Assert(r.Error.Message, qt.Equals,
			"the token of the channel work-bot may not be stored: the secret store is not available; send channels.set_token again")
	})
}

// TestChannelRemove: the secrets go first and the channel second, and a
// failure to remove the secrets removes nothing.
func TestChannelRemove(t *testing.T) {
	t.Parallel()
	remove := `{` + chanBase + `,"id":"` + chanA + `","expected_revision":1}`
	unstore := "unstore telegram " + chanA

	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		res := result[ipc.MutationResult](c, s.peer(c).call(1, ipc.MethodChannelsRemove, jsontext.Value(remove)))
		c.Assert(res.Channel.ID, qt.Equals, chanA)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", unstore, "remove"})
		c.Assert(s.svc.last(), qt.CmpEquals(cmpChannel), application.ChangeChannel{
			Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Key: mustParse(c, keyA, domain.ParseIdempotencyKey),
			ID: mustParse(c, chanA, domain.ParseChannelID), ExpectedRevision: 1,
		})
	})
	t.Run("the secrets cannot be removed", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.secrets.fail(errStore)
		r := s.peer(c).call(1, ipc.MethodChannelsRemove, jsontext.Value(remove))
		c.Assert(code(c, r), qt.Equals, ipc.CodeSecretUnavailable)
		c.Assert(r.Error.Data.Retryable, qt.IsTrue)
		c.Assert(r.Error.Message, qt.Equals, "the channel work-bot is not removed: the secret store is not available, and a "+
			"channel is removed only after its secrets; send channels.remove again")
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", unstore}, qt.Commentf("the channel stays"))
	})
	// The command answers for a channel that is gone, replaying the
	// receipt of its removal, and for a caller it refuses, whose denial it
	// records; no secret is touched for either.
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"a repeat after the removal", fmtErr("the channel does not exist", application.ErrNotFound)},
		{"a caller without the admin scope", fmtErr("the client lacks the admin scope", application.ErrForbidden)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			s := newChannels(c)
			s.svc.set(func(f *fakeChannels) { f.getErr = tc.err })
			result[ipc.MutationResult](c, s.peer(c).call(1, ipc.MethodChannelsRemove, jsontext.Value(remove)))
			c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", "remove"})
		})
	}
	t.Run("another revision", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) {
			f.err = &application.RevisionConflictError{Expected: 3, Current: channelEntity(c)}
		})
		stale := `{` + chanBase + `,"id":"` + chanA + `","expected_revision":3}`
		r := s.peer(c).call(1, ipc.MethodChannelsRemove, jsontext.Value(stale))
		c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
		c.Assert(r.Error.Data.CurrentChannel, qt.IsNotNil)
		c.Assert(r.Error.Data.CurrentChannel.Revision, qt.Equals, int64(1))
		c.Assert(r.Error.Data.Current, qt.IsNil)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", "remove"}, qt.Commentf("the secrets stay with the channel"))
	})
	t.Run("the read fails", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		s := newChannels(c)
		s.svc.set(func(f *fakeChannels) { f.getErr = errors.New("disk I/O error") })
		r := s.peer(c).call(1, ipc.MethodChannelsRemove, jsontext.Value(remove))
		c.Assert(code(c, r), qt.Equals, ipc.CodeInternal)
		c.Assert(s.trace.take(), qt.DeepEquals, []string{"get"})
	})
}

// TestChannelTest: the provider's identity for the stored token, or the
// fault as the answer. It sends no message and changes nothing.
func TestChannelTest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	s.secrets.who = channels.Identity{ID: "4242", Name: "Taskline work", Handle: "taskline_work_bot"}
	p := s.peer(c)

	got := result[ipc.TestChannelResult](c, p.call(1, ipc.MethodChannelsTest, jsontext.Value(chanRef)))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{
		OK: true, Identity: &ipc.ChannelIdentity{ID: "4242", Name: "Taskline work", Handle: "taskline_work_bot"},
	})
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"get", "test telegram " + chanA})

	s.secrets.faulty(fmtErr("identify", &channels.FaultError{Code: domain.FaultUnauthorized, Op: "identify", Status: 401}))
	got = result[ipc.TestChannelResult](c, p.call(2, ipc.MethodChannelsTest, jsontext.Value(chanRef)))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{Fault: "unauthorized", Status: 401})

	s.secrets.faulty(&channels.FaultError{Code: domain.FaultSecretMissing, Op: "identify"})
	got = result[ipc.TestChannelResult](c, p.call(3, ipc.MethodChannelsTest, jsontext.Value(chanRef)))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{Fault: "secret_missing"})

	s.secrets.faulty(context.DeadlineExceeded)
	c.Assert(code(c, p.call(4, ipc.MethodChannelsTest, jsontext.Value(chanRef))), qt.Equals, ipc.CodeCanceled)

	s.svc.set(func(f *fakeChannels) { f.getErr = fmtErr("the client lacks the admin scope", application.ErrForbidden) })
	s.trace.take()
	c.Assert(code(c, p.call(5, ipc.MethodChannelsTest, jsontext.Value(chanRef))), qt.Equals, ipc.CodeForbidden)
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"get"}, qt.Commentf("a refused caller reaches no provider"))
}

func TestChannelTestDeliveryChecksThePlanAndReportsUncertainSends(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	p := s.peer(c)
	params := jsontext.Value(`{"workspace_id":"` + wsID + `","id":"` + chanA + `",` +
		`"deliver":true,"expected_revision":3,"pairing_generation":7}`)
	s.svc.set(func(f *fakeChannels) {
		f.plan = application.ChannelTestDelivery{Decision: channelrouting.Decision{
			Verdict: channelrouting.VerdictRefuse, Refusal: channelrouting.RefusedUnpaired,
		}}
	})
	got := result[ipc.TestChannelResult](c, p.call(1, ipc.MethodChannelsTest, params))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{Refusal: "unpaired"})
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"plan-test"})
	c.Assert(s.svc.last(), qt.Equals, [2]int64{3, 7})

	s.svc.set(func(f *fakeChannels) {
		f.plan = application.ChannelTestDelivery{
			ChannelID: f.entity.Channel.ID(), Decision: channelrouting.Decision{Verdict: channelrouting.VerdictSend},
		}
	})
	got = result[ipc.TestChannelResult](c, p.call(2, ipc.MethodChannelsTest, params))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{OK: true, Sent: true})
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"plan-test", "deliver " + chanA})

	s.secrets.faulty(&channels.FaultError{Code: domain.FaultUnavailable, Op: "send", Ambiguous: true})
	got = result[ipc.TestChannelResult](c, p.call(3, ipc.MethodChannelsTest, params))
	c.Assert(got, qt.DeepEquals, ipc.TestChannelResult{Fault: "unavailable", Uncertain: true})
	c.Assert(s.trace.take(), qt.DeepEquals, []string{"plan-test", "deliver " + chanA})
}

// TestChannelsWithoutASecretStore: a core that keeps no channel secrets
// refuses the methods that need one, changes nothing, and serves the
// others.
func TestChannelsWithoutASecretStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannelsWith(c, func(cfg *local.Config) { cfg.ChannelSecrets = nil })
	p := s.peer(c)
	const want = "this core keeps no channel secrets, so it cannot store, test or remove a channel's token; nothing changed"
	change := `{` + chanBase + `,"id":"` + chanA + `","expected_revision":1}`
	set := `{"workspace_id":"` + wsID + `","id":"` + chanA + `","token":"` + chanToken + `"}`
	for i, tc := range []struct {
		method, params string
		trace          []string
	}{
		// The list is read for its check of the caller alone.
		{ipc.MethodChannelsAdd, `{` + chanBase + `,"name":"home","kind":"telegram","token":"` + chanToken + `"}`, []string{"list"}},
		{ipc.MethodChannelsSetToken, set, []string{"get"}},
		{ipc.MethodChannelsTest, chanRef, []string{"get"}},
		{ipc.MethodChannelsRemove, change, []string{"get"}},
	} {
		r := p.call(i+1, tc.method, jsontext.Value(tc.params))
		c.Assert(code(c, r), qt.Equals, ipc.CodeSecretUnavailable, qt.Commentf("%s", tc.method))
		c.Assert(r.Error.Data.Retryable, qt.IsFalse)
		c.Assert(r.Error.Message, qt.Equals, want)
		c.Assert(s.trace.take(), qt.DeepEquals, tc.trace, qt.Commentf("%s changes nothing", tc.method))
	}
	c.Assert(s.logs.find("channel secret store call failed"), qt.HasLen, 0)

	for i, tc := range []struct{ method, params, event string }{
		{ipc.MethodChannelsList, `{"workspace_id":"` + wsID + `"}`, "list"},
		{ipc.MethodChannelsGet, chanRef, "get"},
		{ipc.MethodChannelsUpdate, `{` + chanChange + `,"name":"work"}`, "update"},
		{ipc.MethodChannelsPause, change, "pause"},
		{ipc.MethodChannelsResume, change, "resume"},
		{ipc.MethodChannelsPair, chanRef, "pair"},
		{ipc.MethodChannelsUnpair, change, "unpair"},
	} {
		r := p.call(i+10, tc.method, jsontext.Value(tc.params))
		c.Assert(r.Error, qt.IsNil, qt.Commentf("%s: %+v", tc.method, r.Error))
		c.Assert(s.trace.take(), qt.DeepEquals, []string{tc.event})
	}

	// A caller that may not manage channels gets forbidden from add, as
	// from any other channels method, and not the state of the core.
	s.svc.set(func(f *fakeChannels) { f.getErr = fmtErr("the client lacks the admin scope", application.ErrForbidden) })
	r := p.call(20, ipc.MethodChannelsAdd, jsontext.Value(`{`+chanBase+`,"name":"home","kind":"telegram","token":"`+chanToken+`"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden)
}

// TestChannelMethodsByScope: hello offers the channels methods to the
// owner and to an admin client and to no other client, and every request
// runs as the session's actor, which the command layer checks.
func TestChannelMethodsByScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		scopes  domain.Scopes
		offered bool
	}{
		{"admin", domain.ScopeAdmin, true},
		{"read", domain.ScopeRead, false},
		{"read write", domain.DefaultScopes, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			s := newChannels(c)
			actor := asClient(c, s.fake, tc.scopes)
			if !tc.offered {
				// The command layer refuses the client whatever hello said.
				refuse := fmtErr("the client lacks the admin scope", application.ErrForbidden)
				s.svc.set(func(f *fakeChannels) { f.err, f.getErr = refuse, refuse })
			}
			p := connect(c, s.server)
			hello := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))
			for _, m := range ipc.ChannelMethods() {
				c.Assert(slices.Contains(hello.Methods, m), qt.Equals, tc.offered, qt.Commentf("%s", m))
			}
			if tc.offered {
				admin := []string{
					ipc.MethodHello, ipc.MethodSourcesSetSchedule, ipc.MethodSourcesRefresh, ipc.MethodSourcesAdd,
					ipc.MethodSourcesSetToken, ipc.MethodSourcesMetrics, ipc.MethodAttentionGet, ipc.MethodAttentionSet,
				}
				c.Assert(hello.Methods, qt.DeepEquals, append(append(admin, ipc.ChannelMethods()...), ipc.CredentialMethods()...),
					qt.Commentf("an admin client reaches channel and schedule administration"))
			}
			change := `{` + chanBase + `,"id":"` + chanA + `","expected_revision":1}`
			set := `{"workspace_id":"` + wsID + `","id":"` + chanA + `","token":"` + chanToken + `"}`
			for i, call := range []struct{ method, params string }{
				{ipc.MethodChannelsList, `{"workspace_id":"` + wsID + `"}`},
				{ipc.MethodChannelsGet, chanRef},
				{ipc.MethodChannelsAdd, `{` + chanBase + `,"name":"home","kind":"telegram","token":"` + chanToken + `"}`},
				{ipc.MethodChannelsSetToken, set},
				{ipc.MethodChannelsUpdate, `{` + chanChange + `,"name":"work"}`},
				{ipc.MethodChannelsPause, change},
				{ipc.MethodChannelsResume, change},
				{ipc.MethodChannelsPair, chanRef},
				{ipc.MethodChannelsUnpair, change},
				{ipc.MethodChannelsTest, chanRef},
				{ipc.MethodChannelsRemove, change},
			} {
				r := p.call(i+2, call.method, jsontext.Value(call.params))
				if tc.offered {
					c.Assert(r.Error, qt.IsNil, qt.Commentf("%s: %+v", call.method, r.Error))
					continue
				}
				c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden, qt.Commentf("%s", call.method))
			}
			s.svc.mu.Lock()
			defer s.svc.mu.Unlock()
			c.Assert(len(s.svc.actors) >= len(ipc.ChannelMethods()), qt.IsTrue)
			for _, a := range s.svc.actors {
				c.Assert(a, qt.CmpEquals(cmpDomain), actor, qt.Commentf("every call runs as the client"))
			}
			if !tc.offered {
				for _, e := range s.trace.take() {
					c.Assert(strings.HasPrefix(e, "store") || strings.HasPrefix(e, "unstore") || strings.HasPrefix(e, "test"), qt.IsFalse,
						qt.Commentf("a refused client reaches no secret: %s", e))
				}
			}
		})
	}
}

// TestChannelMethodsAsTheOwner: a session without a credential runs the
// channels methods as the owner.
func TestChannelMethodsAsTheOwner(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	p := connect(c, s.server)
	hello := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, helloParams()))
	for _, m := range ipc.ChannelMethods() {
		c.Assert(hello.Methods, qt.Contains, m)
	}
	result[ipc.ListChannelsResult](c, p.call(2, ipc.MethodChannelsList, jsontext.Value(`{"workspace_id":"`+wsID+`"}`)))
	s.svc.mu.Lock()
	defer s.svc.mu.Unlock()
	c.Assert(s.svc.actors, qt.CmpEquals(cmpDomain), []application.Actor{{Principal: owner(c).Principal, LocalClient: "test"}})
}

func TestChannelPageLimitsAndCursorExpiry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newChannels(c)
	var list []application.ChannelEntity
	for i := range 21 {
		e := channelEntity(c)
		r := e.Channel.Record()
		r.ID = mustParse(c, fmt.Sprintf("eeeeeeee-0000-4000-8000-%012d", i+1), domain.ParseChannelID)
		var err error
		e.Channel, err = domain.RestoreChannel(r)
		c.Assert(err, qt.IsNil)
		list = append(list, e)
	}
	s.svc.set(func(f *fakeChannels) { f.list = list })
	p := s.peer(c)
	page := func(n int, after string) ipc.ListChannelsResult {
		c.Helper()
		params := jsontext.Value(`{"workspace_id":"` + wsID + `","after_id":"` + after + `"}`)
		return result[ipc.ListChannelsResult](c, p.call(n, ipc.MethodChannelsList, params))
	}
	first := page(1, "")
	c.Assert(first.Channels, qt.HasLen, 20)
	c.Assert(first.NextID, qt.Equals, list[19].Channel.ID().String())
	last := page(2, first.NextID)
	c.Assert(last.Channels, qt.DeepEquals, []ipc.Channel{ipc.ChannelReadOf(list[20])})
	c.Assert(last.NextID, qt.Equals, "")
	exact := page(3, list[0].Channel.ID().String())
	c.Assert(exact.Channels, qt.HasLen, 20)
	c.Assert(exact.NextID, qt.Equals, "")
	s.svc.set(func(f *fakeChannels) { f.list = list[20:] })
	r := p.call(4, ipc.MethodChannelsList, jsontext.Value(`{"workspace_id":"`+wsID+`","after_id":"`+first.NextID+`"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
}
