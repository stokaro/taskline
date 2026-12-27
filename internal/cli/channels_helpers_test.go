package cli_test

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local"
)

// fakeChannels is an in-memory channel layer: the domain rules of a
// channel's settings and pairing, the revision checks and the refusals of
// unknown IDs and taken names of the command layer, and every command
// recorded. It does not replay idempotency keys; the task commands' tests
// cover the shared retry path.
type fakeChannels struct {
	c     *qt.C
	mu    sync.Mutex
	ids   *ids.Sequence
	ws    domain.WorkspaceID
	by    domain.PrincipalID
	list  []application.ChannelEntity
	ticks int

	adds    []application.AddChannel
	updates []application.UpdateChannel
	// changes are the pause, resume, unpair and remove commands, each
	// under its method.
	changes []channelChange
	pairs   []application.PairChannel
}

type channelChange struct {
	method string
	cmd    application.ChangeChannel
}

func newFakeChannels(c *qt.C) *fakeChannels {
	return &fakeChannels{
		c: c, ids: ids.NewSequence("fake-channels"),
		ws: must(c, wsID, domain.ParseWorkspaceID), by: must(c, ownerID, domain.ParsePrincipalID),
	}
}

// now returns the time of the next change. The caller holds the lock.
func (f *fakeChannels) now() time.Time {
	f.ticks++
	return epoch.Add(time.Duration(f.ticks) * time.Minute)
}

func (f *fakeChannels) index(id domain.ChannelID) int {
	return slices.IndexFunc(f.list, func(e application.ChannelEntity) bool { return e.Channel.ID() == id })
}

func (f *fakeChannels) result(method string, e application.ChannelEntity, outcome application.Outcome) application.MutationResult {
	return application.MutationResult{
		Outcome: outcome, CommandType: method, CommitSeq: int64(f.ticks), Entity: e,
		Affected: []application.Affected{{Kind: application.KindChannel, ID: e.Channel.ID().String(), Revision: e.Channel.Revision()}},
	}
}

func (f *fakeChannels) AddChannel(_ context.Context, _ application.Actor, cmd application.AddChannel) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, cmd)
	id := cmd.ID
	if id.IsZero() {
		u, err := f.ids.NewUUID()
		f.c.Assert(err, qt.IsNil)
		id, err = domain.ChannelIDFrom(u)
		f.c.Assert(err, qt.IsNil)
	}
	ch, err := domain.CreateChannel(domain.NewChannel{
		ID: id, WorkspaceID: cmd.Workspace, Name: cmd.Name, Kind: cmd.Kind, Direction: cmd.Direction, Content: cmd.Content,
		MinUrgency: cmd.MinUrgency, Grace: cmd.Grace, Quiet: cmd.Quiet, TimeZone: cmd.TimeZone, Audience: cmd.Audience,
		At: f.now(), By: f.by,
	}, tz.Database{})
	if err != nil {
		return application.MutationResult{}, err
	}
	if f.named(ch.Name(), id) {
		return application.MutationResult{}, domain.Invalid("name", domain.ReasonDuplicate, "another channel is named "+cmd.Name)
	}
	e := application.ChannelEntity{Channel: ch, State: domain.NewChannelState()}
	f.list = append(f.list, e)
	return f.result(application.CommandAddChannel, e, application.OutcomeApplied), nil
}

// named reports whether a channel other than id has the name.
func (f *fakeChannels) named(name domain.ChannelName, id domain.ChannelID) bool {
	return slices.ContainsFunc(f.list, func(e application.ChannelEntity) bool {
		return e.Channel.Name() == name && e.Channel.ID() != id
	})
}

// at returns the index of the channel a change names, at the expected
// revision. The caller holds the lock.
func (f *fakeChannels) at(id domain.ChannelID, rev domain.Revision) (int, error) {
	i := f.index(id)
	if i < 0 {
		return 0, errx.ClassifyNew("the channel does not exist", application.ErrNotFound)
	}
	if f.list[i].Channel.Revision() != rev {
		return 0, &application.RevisionConflictError{Expected: rev, Current: f.list[i]}
	}
	return i, nil
}

func (f *fakeChannels) UpdateChannel(
	_ context.Context, _ application.Actor, cmd application.UpdateChannel,
) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, cmd)
	i, err := f.at(cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return application.MutationResult{}, err
	}
	next, changed, err := f.list[i].Channel.Update(cmd.Patch, f.now(), f.by, tz.Database{})
	if err != nil {
		return application.MutationResult{}, err
	}
	if f.named(next.Name(), cmd.ID) {
		return application.MutationResult{}, domain.Invalid("name", domain.ReasonDuplicate, "another channel is named "+next.Name().String())
	}
	return f.changed(application.CommandUpdateChannel, i, next, len(changed)), nil
}

// changed stores next as channel i and returns the result of the command,
// applied when it changed something.
func (f *fakeChannels) changed(method string, i int, next domain.Channel, changes int) application.MutationResult {
	f.list[i].Channel = next
	outcome := application.OutcomeUnchanged
	if changes > 0 {
		outcome = application.OutcomeApplied
	}
	return f.result(method, f.list[i], outcome)
}

func (f *fakeChannels) setPaused(method string, cmd application.ChangeChannel, paused bool) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, channelChange{method, cmd})
	i, err := f.at(cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return application.MutationResult{}, err
	}
	next, changed, err := f.list[i].Channel.SetPaused(paused, f.now(), f.by)
	if err != nil {
		return application.MutationResult{}, err
	}
	return f.changed(method, i, next, len(changed)), nil
}

func (f *fakeChannels) PauseChannel(
	_ context.Context, _ application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	return f.setPaused(application.CommandPauseChannel, cmd, true)
}

func (f *fakeChannels) ResumeChannel(
	_ context.Context, _ application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	return f.setPaused(application.CommandResumeChannel, cmd, false)
}

func (f *fakeChannels) RemoveChannel(
	_ context.Context, _ application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, channelChange{application.CommandRemoveChannel, cmd})
	i, err := f.at(cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return application.MutationResult{}, err
	}
	removed, err := f.list[i].Channel.Removed(f.now(), f.by)
	if err != nil {
		return application.MutationResult{}, err
	}
	e := application.ChannelEntity{Channel: removed, State: f.list[i].State}
	f.list = slices.Delete(f.list, i, i+1)
	return f.result(application.CommandRemoveChannel, e, application.OutcomeApplied), nil
}

func (f *fakeChannels) UnpairChannel(
	_ context.Context, _ application.Actor, cmd application.ChangeChannel,
) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, channelChange{application.CommandUnpairChannel, cmd})
	i, err := f.at(cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return application.MutationResult{}, err
	}
	pairing, cleared := f.list[i].State.Pairing.Clear()
	f.list[i].State.Pairing = pairing
	f.now()
	changes := 0
	if cleared {
		changes = 1
	}
	return f.changed(application.CommandUnpairChannel, i, f.list[i].Channel, changes), nil
}

// pairingRandom is the randomness of the fake's pairing codes, so the
// code of the first challenge is the same in every run.
const pairingRandom = "0123456789abcdefghij"

func (f *fakeChannels) PairChannel(
	_ context.Context, _ application.Actor, cmd application.PairChannel,
) (application.PairingStarted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairs = append(f.pairs, cmd)
	i := f.index(cmd.ID)
	if i < 0 {
		return application.PairingStarted{}, errx.ClassifyNew("the channel does not exist", application.ErrNotFound)
	}
	if f.list[i].Channel.Record().Paused {
		return application.PairingStarted{}, domain.Invalid("id", domain.ReasonInvalidValue,
			"the channel is paused and takes no answer; resume it first")
	}
	code, err := domain.NewPairingCode(strings.NewReader(pairingRandom[len(f.pairs)-1:]))
	f.c.Assert(err, qt.IsNil)
	f.list[i].State.Pairing = f.list[i].State.Pairing.Begin(code, f.now())
	return application.PairingStarted{
		Channel: f.list[i], Code: code, ExpiresAt: f.list[i].State.Pairing.ExpiresAt, CommitSeq: int64(f.ticks),
	}, nil
}

func (f *fakeChannels) ListChannels(context.Context, application.Actor, domain.WorkspaceID) ([]application.ChannelEntity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.list)
	slices.SortFunc(out, func(a, b application.ChannelEntity) int {
		return cmp.Compare(a.Channel.Name().String(), b.Channel.Name().String())
	})
	return out, nil
}

func (f *fakeChannels) GetChannel(
	_ context.Context, _ application.Actor, _ domain.WorkspaceID, id domain.ChannelID,
) (application.ChannelEntity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 {
		return application.ChannelEntity{}, errx.ClassifyNew("the channel does not exist", application.ErrNotFound)
	}
	return f.list[i], nil
}

func (f *fakeChannels) PlanChannelTest(
	ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.ChannelID,
	revision domain.Revision, generation int64,
) (application.ChannelTestDelivery, error) {
	e, err := f.GetChannel(ctx, actor, ws, id)
	if err != nil {
		return application.ChannelTestDelivery{}, err
	}
	if e.Channel.Revision() != revision || e.State.Pairing.Generation != generation {
		return application.ChannelTestDelivery{}, errx.ClassifyNew("the channel changed", application.ErrRevisionConflict)
	}
	return application.ChannelTestDelivery{
		ChannelID: id, Kind: e.Channel.Record().Kind, Peer: e.State.Pairing.Peer,
		Decision: channelrouting.Test(channelrouting.Target{Channel: e.Channel, State: e.State}),
	}, nil
}

// learn changes the state of the channel with the name, as the runner
// does while the channel runs.
func (f *fakeChannels) learn(name string, change func(e *application.ChannelEntity)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.list, func(e application.ChannelEntity) bool { return e.Channel.Name().String() == name })
	f.c.Assert(i >= 0, qt.IsTrue)
	change(&f.list[i])
}

// fakeTokens is the secret side of the channels methods: it keeps the
// token of each channel and answers a test from it.
type fakeTokens struct {
	mu     sync.Mutex
	tokens map[domain.ChannelID]string
	// stores counts the tokens stored.
	stores int
	err    error
	fault  *channels.FaultError
}

func newFakeTokens() *fakeTokens { return &fakeTokens{tokens: map[domain.ChannelID]string{}} }

func (s *fakeTokens) StoreSecrets(_ context.Context, _ domain.ChannelKind, id domain.ChannelID, token []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.tokens[id], s.stores = string(token), s.stores+1
	return nil
}

func (s *fakeTokens) RemoveSecrets(_ context.Context, _ domain.ChannelKind, id domain.ChannelID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	delete(s.tokens, id)
	return nil
}

func (s *fakeTokens) Test(_ context.Context, _ domain.ChannelKind, id domain.ChannelID) (channels.Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tokens[id]; !ok {
		return channels.Identity{}, &channels.FaultError{Code: domain.FaultSecretMissing, Op: "identify"}
	}
	if s.fault != nil {
		return channels.Identity{}, s.fault
	}
	return channels.Identity{ID: "4242", Name: "Taskline work", Handle: "taskline_work_bot"}, nil
}

func (s *fakeTokens) DeliverTest(ctx context.Context, delivery application.ChannelTestDelivery) error {
	_, err := s.Test(ctx, delivery.Kind, delivery.ChannelID)
	return err
}

func (s *fakeTokens) set(fn func(s *fakeTokens)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

// all returns every token the secret side holds.
func (s *fakeTokens) all() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, token := range s.tokens {
		out[id.String()] = token
	}
	return out
}

// tokenInput is a standard input that holds the same text for every
// command: once it is read to its end, it starts again.
type tokenInput struct {
	text string
	rest *strings.Reader
}

func (t *tokenInput) Read(p []byte) (int, error) {
	if t.rest == nil {
		t.rest = strings.NewReader(t.text)
	}
	n, err := t.rest.Read(p)
	if errors.Is(err, io.EOF) {
		t.rest = nil
	}
	return n, err
}

// channelsHarness serves the fake core with the fake channel and group
// services and the fake secret side, and gives every command cliToken on
// its standard input.
func channelsHarness(c *qt.C) (*harness, *fakeChannels, *fakeTokens) {
	c.Helper()
	h := newHarness(c)
	f := newFakeCore(c)
	ch, tokens := newFakeChannels(c), newFakeTokens()
	f.ChannelService, f.GroupService = ch, newFakeGroups(c)
	h.serveWith(f, func(cfg *local.Config) { cfg.ChannelSecrets = tokens })
	h.env.Stdin = &tokenInput{text: cliToken + "\n"}
	return h, ch, tokens
}

// channelID returns the n-th ID the fake channel service generates.
func channelID(c *qt.C, n int) string {
	c.Helper()
	s := ids.NewSequence("fake-channels")
	var id string
	for range n {
		u, err := s.NewUUID()
		c.Assert(err, qt.IsNil)
		id = u.String()
	}
	return id
}
