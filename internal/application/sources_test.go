package application_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// The source every collection test reads: the account and the resource of
// [env.addSource].
const (
	sourceAccount  = "dev@acme.example"
	sourceResource = "acme/web"
)

// collection reads a fake source into the command layer through the
// collector.
type collection struct {
	e      *env
	conn   domain.SourceConnection
	source *fake.Source
	access contract.Access
	limit  int
	// maxPages is the page budget of a scan; zero is the collector's.
	maxPages int
	// at is the minute the next scan is told.
	at int
	// beforeCommit, when set, runs once right before the next commit of
	// a page.
	beforeCommit func()
}

func (e *env) collect(conn domain.SourceConnection, cfg fake.Config) *collection {
	e.c.Helper()
	cfg.Provider = conn.Record().Provider
	source := fake.New(cfg)
	return &collection{
		e: e, conn: conn, source: source, limit: 2,
		access: contract.Access{Engine: source.Manifest().Engine, Capability: source.Manifest().Capabilities[0]},
	}
}

func minute(n int) time.Time {
	return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute)
}

func (k *collection) put(id, title string, at int) {
	k.source.Put(sourceAccount, sourceResource, fake.Object{ID: id, Title: title, Body: "Body of " + title, At: minute(at)})
}

func (k *collection) position() contract.Progress {
	k.e.c.Helper()
	p, err := k.e.svc.SourcePosition(k.e.c.Context(), k.e.actor.Principal, k.e.ws, k.conn.ID(), sourceResource)
	k.e.c.Assert(err, qt.IsNil)
	return p
}

func (k *collection) move(from, to contract.Progress) error {
	return k.e.svc.MoveSourceProgress(k.e.c.Context(), k.e.actor.Principal, application.MoveSourceProgress{
		Workspace: k.e.ws, Connection: k.conn.ID(), Resource: sourceResource, From: from, To: to,
	})
}

// scanned is what one run of a collection did.
type scanned struct {
	changes []application.EvidenceChange
	pages   []application.SourcePage
	// lost reports that the run lost a page before it committed it.
	lost bool
	err  error
	// inFlight reports that the run used up its page budget, and
	// expirations counts the cursors that expired during it.
	inFlight    bool
	expirations int
}

// material returns the changes of the run that are material.
func (s scanned) material() []contract.Change {
	var out []contract.Change
	for _, c := range s.changes {
		if c.Change.Material() {
			out = append(out, c.Change)
		}
	}
	return out
}

// run is one run: a full resynchronization or not, and the page it loses
// before the commit, from 1, or 0 for none.
type run struct {
	gather domain.TaskID
	resync bool
	lose   int
}

// errLost is the failure of a run that lost a page before its commit.
var errLost = errors.New("the run lost the page")

// scan runs one scan through the collector, which routes the
// acquisition, reads the pages and commits them, until the scan in flight
// ends, an acquisition or a commit fails or the run loses a page.
func (k *collection) scan(r run) scanned {
	k.e.c.Helper()
	k.at += 10
	core := &faultyCore{Service: k.e.svc, lose: r.lose, before: k.beforeCommit}
	k.beforeCommit = nil
	col, err := collector.New(collector.Config{
		Core: core, Adapters: k.adapters(), Owner: k.e.actor, Clock: fixedClock(minute(k.at)), PageLimit: k.limit,
		MaxPages: k.maxPages,
	})
	k.e.c.Assert(err, qt.IsNil)
	res, err := col.Scan(k.e.c.Context(), collector.Job{
		Workspace: k.e.ws, Connection: k.conn.ID(), Resource: sourceResource, Capability: k.access.Capability,
		Resync: r.resync, GatherTask: r.gather,
	})
	if k.maxPages == 0 {
		k.e.c.Assert(res.InFlight, qt.IsFalse, qt.Commentf("the scan did not end"))
	}
	return scanned{
		changes: res.Changes, pages: res.Pages, lost: errors.Is(err, errLost), err: err, inFlight: res.InFlight,
		expirations: res.Expirations,
	}
}

func (k *collection) adapters() *contract.Registry {
	k.e.c.Helper()
	r, err := contract.NewRegistry(k.source)
	k.e.c.Assert(err, qt.IsNil)
	return r
}

// faultyCore is the command layer as a collector sees it, with faults: it
// loses the page of the commit numbered lose, from 1, and runs before
// once right before the first commit.
type faultyCore struct {
	*application.Service
	lose    int
	before  func()
	commits int
}

func (f *faultyCore) CommitSourcePage(
	ctx context.Context, owner domain.PrincipalID, cmd application.CommitSourcePage,
) (application.SourcePage, error) {
	f.commits++
	if f.commits == f.lose {
		return application.SourcePage{}, errLost
	}
	if f.before != nil {
		f.before()
		f.before = nil
	}
	return f.Service.CommitSourcePage(ctx, owner, cmd)
}

// fixedClock is a clock that tells one time.
type fixedClock time.Time

func (f fixedClock) Now() time.Time { return time.Time(f) }

// ok runs a scan that must not fail.
func (k *collection) ok(r run) scanned {
	k.e.c.Helper()
	out := k.scan(r)
	k.e.c.Assert(out.err, qt.IsNil)
	k.e.c.Assert(out.lost, qt.IsFalse)
	return out
}

// evidence returns the evidence the store holds of the object.
func (k *collection) evidence(id string) application.Evidence {
	k.e.c.Helper()
	ev, ok := k.heldEvidence(id)
	if !ok {
		k.e.c.Fatalf("no evidence of %s", id)
	}
	return ev
}

// heldEvidence returns the evidence the store holds of the object, and
// whether it holds any.
func (k *collection) heldEvidence(id string) (application.Evidence, bool) {
	held := k.e.store.snapshot().collection.evidence
	for evID := range held {
		if ev := held[evID]; ev.Connection == k.conn.ID() && ev.ExternalID == id {
			return ev, true
		}
	}
	return application.Evidence{}, false
}

// proposal returns the proposal of the object, and whether it has one.
func (k *collection) proposal(id string) (domain.CaptureProposal, bool) {
	key := domain.NewTaskDedupeKey(k.conn.ID(), id)
	held := k.e.store.snapshot().collection.proposals
	for pid := range held {
		if p := held[pid]; p.Record().DedupeKey == key {
			return p, true
		}
	}
	return domain.CaptureProposal{}, false
}

func (k *collection) pending(id string) domain.CaptureProposal {
	k.e.c.Helper()
	p, ok := k.proposal(id)
	k.e.c.Assert(ok, qt.IsTrue, qt.Commentf("no proposal for %s", id))
	k.e.c.Assert(p.State(), qt.Equals, domain.ProposalPending)
	return p
}

// A first scan stores the evidence of every object with the origin of its
// connection and proposes a task for each; it creates no task. Each page
// that proposed something is one commit: a change record per proposal and
// one audit record of the system.
func TestCommitSourcePageStoresEvidenceAndProposes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme").ID()
	k := e.collect(e.addSource(acme, domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		k.put(id, "Task "+id, i+1)
	}
	before := e.store.snapshot()
	got := k.ok(run{})
	c.Assert(got.material(), qt.DeepEquals, []contract.Change{contract.ChangeNew, contract.ChangeNew, contract.ChangeNew})
	c.Assert(got.pages, qt.HasLen, 2)

	after := e.store.snapshot()
	c.Assert(after.tasks, qt.HasLen, len(before.tasks), qt.Commentf("collection creates no task"))
	c.Assert(after.collection.evidence, qt.HasLen, 3)
	ev := k.evidence("a")
	c.Assert(ev.Title, qt.Equals, "Task a")
	c.Assert(ev.Body, qt.Equals, "Body of Task a")
	c.Assert(ev.Revision, qt.Equals, domain.Revision(1))
	c.Assert(ev.State, qt.Equals, application.EvidencePresent)
	c.Assert(ev.Origin, qt.Equals, domain.OrganizationOrigin(acme))
	c.Assert(ev.Engine, qt.Equals, domain.EngineAPI)
	c.Assert(ev.Resource, qt.Equals, sourceResource)
	c.Assert(ev.Generation, qt.Equals, int64(1))
	c.Assert(ev.UpdatedAt, qt.Equals, minute(1))
	c.Assert(application.CheckEvidence(ev), qt.IsNil)

	p := k.pending("a")
	c.Assert(p.Evidence(), qt.Equals, ev.ID)
	c.Assert(p.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(after.collection.proposals, qt.HasLen, 3)

	// One durable work entry per piece of new evidence.
	effects := after.effects[len(before.effects):]
	c.Assert(effects, qt.HasLen, 3)
	for _, f := range effects {
		c.Assert(f.Kind, qt.Equals, application.EffectEvidenceChanged)
		c.Assert(f.Workspace, qt.Equals, e.ws)
	}
	c.Assert(effects[0].DedupeKey, qt.Equals, "evidence:"+ev.ID.String()+":1")
	c.Assert(string(effects[0].Payload), qt.Equals, `{"evidence_id":"`+ev.ID.String()+`","revision":1,"change":"new"}`)

	// Two pages, two commits: each with its sequence, its change records
	// and its audit record.
	c.Assert(got.pages[0].CommitSeq, qt.Equals, before.seq[e.ws]+1)
	c.Assert(got.pages[1].CommitSeq, qt.Equals, before.seq[e.ws]+2)
	changes := after.changes[len(before.changes):]
	c.Assert(changes, qt.HasLen, 3)
	for _, ch := range changes {
		c.Assert(ch.Kind, qt.Equals, application.KindProposal)
		c.Assert(ch.Revision, qt.Equals, domain.Revision(1))
		c.Assert(ch.Op, qt.Equals, application.ChangeChanged)
	}
	audits := after.audits[len(before.audits):]
	c.Assert(audits, qt.HasLen, 2)
	for _, a := range audits {
		c.Assert(a.CommandType, qt.Equals, application.CommandCommitSourcePage)
		c.Assert(a.ClientKind, qt.Equals, application.ClientSystem)
		c.Assert(a.Reason, qt.Equals, application.ReasonSourceCollected)
		c.Assert(a.Outcome, qt.Equals, application.OutcomeApplied)
		c.Assert(a.Actor, qt.Equals, e.actor.Principal)
		c.Assert(application.CheckAuditRecord(a), qt.IsNil)
	}
	c.Assert(audits[0].Affected, qt.HasLen, 2)
	c.Assert(audits[0].Affected[0].Fields, qt.DeepEquals, []string{"state"})

	// The position is where the scan ended.
	pos := k.position()
	c.Assert(pos.Scanning, qt.IsFalse)
	c.Assert(pos.Through, qt.Equals, minute(10))
	c.Assert(pos.Pages, qt.Equals, 2)
}

// A personal source gives its evidence a personal origin.
func TestCommitSourcePageOfAPersonalSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(domain.OrganizationID{}, domain.EngineAgentCLI), fake.Config{Engine: domain.EngineAgentCLI})
	k.put("a", "Task a", 1)
	k.ok(run{})
	c.Assert(k.evidence("a").Origin, qt.Equals, domain.PersonalOrigin())
	c.Assert(k.evidence("a").Engine, qt.Equals, domain.EngineAgentCLI)
}

// Reading a source again stores nothing new: no proposal, no work entry,
// no change record and no audit record, whatever the reason for the
// repeat. Only the position and the listing of the evidence move.
func TestRepeatedInputIsANoOp(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]fake.Config{"delta": {}, "window": {Mode: fake.ModeWindow}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), cfg)
			for i, id := range []string{"a", "b", "c"} {
				k.put(id, "Task "+id, i+1)
			}
			k.ok(run{})
			before := e.store.snapshot()
			for _, r := range []run{{}, {resync: true}, {}} {
				got := k.ok(r)
				c.Assert(got.material(), qt.HasLen, 0)
				for _, p := range got.pages {
					c.Assert(p.CommitSeq, qt.Equals, int64(0))
				}
			}
			after := e.store.snapshot()
			c.Assert(after.effects, qt.HasLen, len(before.effects))
			c.Assert(after.audits, qt.HasLen, len(before.audits))
			c.Assert(after.changes, qt.HasLen, len(before.changes))
			c.Assert(after.seq[e.ws], qt.Equals, before.seq[e.ws])
			c.Assert(after.collection.proposals, qt.CmpEquals(cmpState...), before.collection.proposals)
			c.Assert(k.evidence("a").Revision, qt.Equals, domain.Revision(1))
			// The full scan listed the object again.
			c.Assert(k.evidence("a").Generation > 1, qt.IsTrue)
		})
	}
}

// An edit moves the evidence and its pending proposal to the next
// revision and queues one work entry; a new version with the same content
// moves neither and queues nothing.
func TestSourceEditMovesEvidenceAndPendingProposal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	k.ok(run{})
	id := k.evidence("a").ID

	k.put("a", "Task a, edited", 11)
	before := e.store.snapshot()
	got := k.ok(run{})
	c.Assert(got.changes, qt.CmpEquals(cmpDomain),
		[]application.EvidenceChange{{Evidence: id, ExternalID: "a", Change: contract.ChangeChanged}})
	ev := k.evidence("a")
	c.Assert(ev.ID, qt.Equals, id)
	c.Assert(ev.Revision, qt.Equals, domain.Revision(2))
	c.Assert(ev.Title, qt.Equals, "Task a, edited")
	c.Assert(ev.Version, qt.Equals, "r2")
	p := k.pending("a")
	c.Assert(p.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(p.Record().EvidenceRevision, qt.Equals, domain.Revision(2))
	after := e.store.snapshot()
	c.Assert(after.effects, qt.HasLen, len(before.effects)+1)
	c.Assert(after.effects[len(after.effects)-1].DedupeKey, qt.Equals, "evidence:"+id.String()+":2")
	c.Assert(after.collection.proposals, qt.HasLen, 1)

	// The same content under a new version: the version and the time
	// move, nothing else does.
	k.put("a", "Task a, edited", 21)
	before = e.store.snapshot()
	got = k.ok(run{})
	c.Assert(got.changes, qt.CmpEquals(cmpDomain),
		[]application.EvidenceChange{{Evidence: id, ExternalID: "a", Change: contract.ChangeTouched}})
	ev = k.evidence("a")
	c.Assert(ev.Revision, qt.Equals, domain.Revision(2))
	c.Assert(ev.Version, qt.Equals, "r3")
	c.Assert(ev.UpdatedAt, qt.Equals, minute(21))
	after = e.store.snapshot()
	c.Assert(after.effects, qt.HasLen, len(before.effects))
	c.Assert(after.audits, qt.HasLen, len(before.audits))
	c.Assert(k.pending("a").Revision(), qt.Equals, domain.Revision(2))
}

// What the source does to an object decides its pending proposal: closed,
// deleted or lost supersedes it, and it is pending again once the object
// asks for something again. The evidence is marked, never erased.
func TestSourceStateSupersedesAndRevivesAProposal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	k.ok(run{})
	state := func() (domain.ProposalState, domain.SupersededReason) {
		p, ok := k.proposal("a")
		c.Assert(ok, qt.IsTrue)
		return p.State(), p.Record().Superseded
	}

	k.source.Put(sourceAccount, sourceResource, fake.Object{ID: "a", Title: "Task a", Body: "Body of Task a", Done: true, At: minute(11)})
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeChanged})
	st, reason := state()
	c.Assert(st, qt.Equals, domain.ProposalSuperseded)
	c.Assert(reason, qt.Equals, domain.SupersededClosed)

	k.put("a", "Task a", 21)
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeChanged})
	st, _ = state()
	c.Assert(st, qt.Equals, domain.ProposalPending)

	k.source.Delete(sourceAccount, sourceResource, "a", minute(31))
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeDeleted})
	st, reason = state()
	c.Assert(st, qt.Equals, domain.ProposalSuperseded)
	c.Assert(reason, qt.Equals, domain.SupersededDeleted)
	gone := k.evidence("a")
	c.Assert(gone.State, qt.Equals, application.EvidenceDeleted)
	c.Assert(gone.Title, qt.Equals, "Task a", qt.Commentf("the evidence keeps the content it had"))
	c.Assert(gone.UpdatedAt, qt.Equals, minute(31))

	k.put("a", "Task a is back", 41)
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeRestored})
	st, _ = state()
	c.Assert(st, qt.Equals, domain.ProposalPending)
	c.Assert(k.evidence("a").State, qt.Equals, application.EvidencePresent)
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 1, qt.Commentf("one proposal through every state"))
}

// An object the source closed before it was ever seen gets no proposal,
// and gets one once it is open.
func TestClosedObjectIsNotProposed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.source.Put(sourceAccount, sourceResource, fake.Object{ID: "a", Title: "Task a", Done: true, At: minute(1)})
	audits := len(e.store.snapshot().audits)
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeNew})
	_, ok := k.proposal("a")
	c.Assert(ok, qt.IsFalse)
	c.Assert(e.store.snapshot().audits, qt.HasLen, audits, qt.Commentf("a page that proposed nothing is not audited"))
	k.put("a", "Task a", 11)
	k.ok(run{})
	k.pending("a")
}

// A source without tombstones shows a deletion only by a full scan that
// no longer lists the object: the evidence goes missing, the proposal is
// superseded, and both come back when the object is listed again.
func TestFullScanMarksUnlistedEvidenceMissing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{Mode: fake.ModeWindow})
	for i, id := range []string{"a", "b", "c"} {
		k.put(id, "Task "+id, i+1)
	}
	k.ok(run{})
	k.source.Delete(sourceAccount, sourceResource, "b", minute(11))
	c.Assert(k.ok(run{}).material(), qt.HasLen, 0, qt.Commentf("a scan of changes shows no deletion"))
	c.Assert(k.evidence("b").State, qt.Equals, application.EvidencePresent)

	got := k.ok(run{resync: true})
	c.Assert(got.changes[len(got.changes)-1], qt.Equals,
		application.EvidenceChange{Evidence: k.evidence("b").ID, ExternalID: "b", Change: contract.ChangeMissing})
	c.Assert(got.material(), qt.DeepEquals, []contract.Change{contract.ChangeMissing})
	lost := k.evidence("b")
	c.Assert(lost.State, qt.Equals, application.EvidenceMissing)
	c.Assert(lost.Revision, qt.Equals, domain.Revision(2))
	c.Assert(lost.Title, qt.Equals, "Task b")
	p, _ := k.proposal("b")
	c.Assert(p.State(), qt.Equals, domain.ProposalSuperseded)
	c.Assert(p.Record().Superseded, qt.Equals, domain.SupersededMissing)
	k.pending("a")
	// A second full scan does not mark it again.
	c.Assert(k.ok(run{resync: true}).material(), qt.HasLen, 0)

	k.put("b", "Task b", 51)
	c.Assert(k.ok(run{}).material(), qt.DeepEquals, []contract.Change{contract.ChangeRestored})
	c.Assert(k.evidence("b").State, qt.Equals, application.EvidencePresent)
	k.pending("b")
}

// A scan that cannot enumerate its scope never shows an absence: a
// selective search that no longer lists an object marks nothing.
func TestSelectiveScanMarksNothingMissing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{Mode: fake.ModeWindow, Selective: true})
	k.put("a", "Task a", 1)
	k.put("b", "Task b", 2)
	k.ok(run{})
	k.source.Delete(sourceAccount, sourceResource, "b", minute(11))
	c.Assert(k.ok(run{resync: true}).material(), qt.HasLen, 0)
	c.Assert(k.evidence("b").State, qt.Equals, application.EvidencePresent)
	k.pending("b")
}

// The end of a full scan marks at most MaxMissingPerCommit pieces of
// evidence missing and says that it left some; the next full scan marks
// the rest.
func TestMissingEvidenceIsMarkedInBoundedCommits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{Mode: fake.ModeWindow, MaxPage: 500})
	k.limit = 500
	total := application.MaxMissingPerCommit + 2
	for i := range total {
		k.source.Put(sourceAccount, sourceResource, fake.Object{ID: "o" + time.Duration(i).String(), Title: "Task", At: minute(1)})
	}
	k.put("keep", "Kept", 2)
	k.ok(run{})
	for i := range total {
		k.source.Delete(sourceAccount, sourceResource, "o"+time.Duration(i).String(), minute(11))
	}
	got := k.ok(run{resync: true})
	c.Assert(got.material(), qt.HasLen, application.MaxMissingPerCommit)
	c.Assert(got.pages[len(got.pages)-1].MissingTruncated, qt.IsTrue)
	got = k.ok(run{resync: true})
	c.Assert(got.material(), qt.HasLen, 2)
	c.Assert(got.pages[len(got.pages)-1].MissingTruncated, qt.IsFalse)
	c.Assert(k.evidence("keep").State, qt.Equals, application.EvidencePresent)
}

// The tombstone of an object that was never held stores no evidence and
// no proposal; its version is on record, so it stays a repeat.
func TestTombstoneOfAnObjectNeverHeld(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	k.ok(run{})
	k.put("b", "Task b", 11)
	k.source.Delete(sourceAccount, sourceResource, "b", minute(12))
	got := k.ok(run{})
	// The log holds the creation and the deletion: the object is stored
	// and marked deleted, and its proposal is superseded.
	c.Assert(got.material(), qt.DeepEquals, []contract.Change{contract.ChangeNew, contract.ChangeDeleted})
	c.Assert(k.evidence("b").State, qt.Equals, application.EvidenceDeleted)

	k.source.PutRaw(sourceAccount, sourceResource, contract.Item{ExternalID: "ghost", Version: "r9", Deleted: true, UpdatedAt: minute(20)})
	got = k.ok(run{})
	c.Assert(got.changes, qt.CmpEquals(cmpDomain), []application.EvidenceChange{{ExternalID: "ghost", Change: contract.ChangeNone}})
	snap := e.store.snapshot()
	c.Assert(snap.collection.evidence, qt.HasLen, 2)
	c.Assert(snap.collection.versions[versionKey{k.conn.ID(), "ghost", "r9"}], qt.IsTrue)
}

// The commit is fenced by the position: a page read from a position that
// the store no longer holds is refused whole, and so is a move from one.
func TestCommitSourcePageIsFencedByThePosition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	stale := k.position().Begin(minute(5), contract.DefaultWindow())
	c.Assert(k.move(k.position(), stale), qt.IsNil)
	k.ok(run{})
	before := e.store.snapshot()

	commit := func(p contract.Progress) error {
		_, err := e.svc.CommitSourcePage(t.Context(), e.actor.Principal, application.CommitSourcePage{
			Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource, Progress: p,
			Page:   contract.Checked{Observations: []contract.Observation{{ExternalID: "x", Version: "r1", UpdatedAt: minute(1)}}},
			Access: k.access, Manifest: k.source.Manifest(),
		})
		return err
	}
	err := commit(stale)
	c.Assert(err, qt.ErrorIs, application.ErrSourceMoved)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(k.move(stale, stale.Commit(contract.Checked{})), qt.ErrorIs, application.ErrSourceMoved)
	// A position without a scan in flight takes no page.
	c.Assert(commit(k.position()), qt.ErrorMatches, "a page is committed to a scan in flight.*")
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
}

func TestCommitSourcePageRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	begun := contract.Progress{}.Begin(minute(1), contract.DefaultWindow())
	for name, tc := range map[string]struct {
		change func(*application.CommitSourcePage, *domain.PrincipalID)
		want   error
	}{
		"a resource the connection does not select": {
			func(cmd *application.CommitSourcePage, _ *domain.PrincipalID) { cmd.Resource = "acme/other" }, domain.ErrValidation,
		},
		"an unknown connection": {
			func(cmd *application.CommitSourcePage, _ *domain.PrincipalID) {
				id, err := domain.SourceConnectionIDFrom(e.uuid())
				c.Assert(err, qt.IsNil)
				cmd.Connection = id
			}, application.ErrNotFound,
		},
		"an owner who is no member": {
			func(_ *application.CommitSourcePage, owner *domain.PrincipalID) { *owner = e.principal() }, application.ErrNotFound,
		},
		"another workspace": {
			func(cmd *application.CommitSourcePage, _ *domain.PrincipalID) { cmd.Workspace = e.workspace() }, application.ErrNotFound,
		},
	} {
		// The cases share the store and run in turn: what follows the loop
		// checks that none of them stored anything.
		cmd := application.CommitSourcePage{
			Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource, Progress: begun, Access: k.access,
			Manifest: k.source.Manifest(),
		}
		owner := e.actor.Principal
		tc.change(&cmd, &owner)
		_, err := e.svc.CommitSourcePage(t.Context(), owner, cmd)
		c.Assert(err, qt.ErrorIs, tc.want, qt.Commentf(name))
		c.Assert(e.svc.MoveSourceProgress(t.Context(), owner, application.MoveSourceProgress{
			Workspace: cmd.Workspace, Connection: cmd.Connection, Resource: cmd.Resource, To: begun,
		}), qt.ErrorIs, tc.want, qt.Commentf(name))
		_, err = e.svc.SourcePosition(t.Context(), owner, cmd.Workspace, cmd.Connection, cmd.Resource)
		c.Assert(err, qt.ErrorIs, tc.want, qt.Commentf(name))
	}
	c.Assert(e.store.snapshot().collection, qt.CmpEquals(cmpState...), memCollection{})
}

// A page whose transaction fails stores nothing, the position included;
// the page is read again and stored once. A run that loses a page before
// the commit does the same.
func TestFailedCommitLosesNothingAndRepeatsNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		k.put(id, "Task "+id, i+1)
	}
	first := k.scan(run{lose: 2})
	c.Assert(first.lost, qt.IsTrue)
	c.Assert(first.pages, qt.HasLen, 1)
	held := e.store.snapshot()

	// The store fails the transaction of the next page after its function
	// ran, as a disk that fills at the commit does.
	boom := errors.New("disk full")
	k.beforeCommit = func() { e.store.fail = boom }
	second := k.scan(run{})
	c.Assert(second.err, qt.ErrorIs, boom)
	c.Assert(second.pages, qt.HasLen, 0)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), held, qt.Commentf("a failed commit stored something"))

	third := k.ok(run{})
	stored := slices.Concat(first.changes, third.changes)
	var news []string
	for _, ch := range stored {
		c.Assert(ch.Change, qt.Equals, contract.ChangeNew)
		news = append(news, ch.ExternalID)
	}
	slices.Sort(news)
	c.Assert(news, qt.DeepEquals, []string{"a", "b", "c", "d", "e"})
	snap := e.store.snapshot()
	c.Assert(snap.collection.evidence, qt.HasLen, 5)
	c.Assert(snap.collection.proposals, qt.HasLen, 5)
	c.Assert(snap.effects, qt.HasLen, 5)
}

// An expired cursor starts the scan again; what was stored stays, and
// nothing is proposed twice.
func TestExpiredCursorRebuildsWithoutDuplicates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		k.put(id, "Task "+id, i+1)
	}
	k.ok(run{})
	k.put("d", "Task d", 11)
	k.source.ExpireCursors()
	got := k.ok(run{})
	c.Assert(got.material(), qt.DeepEquals, []contract.Change{contract.ChangeNew})
	c.Assert(k.position().Expirations, qt.Equals, int64(1))
	snap := e.store.snapshot()
	c.Assert(snap.collection.evidence, qt.HasLen, 4)
	c.Assert(snap.collection.proposals, qt.HasLen, 4)
}

// Retention removes the cached content of evidence whose proposal was
// decided once it is old enough, and keeps the evidence of a pending
// proposal whole. What stays still deduplicates: an unchanged object read
// again stores nothing, and one that changed at the source is stored
// whole again. The accepted task keeps its text.
func TestPruneEvidenceRemovesOldContent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	_, err := e.dismiss(k.pending("b"))
	c.Assert(err, qt.IsNil)
	accepted, err := e.accept(k.pending("c"))
	c.Assert(err, qt.IsNil)
	prune := func(cmd application.PruneEvidence) (int, error) {
		cmd.Workspace = e.ws
		return e.svc.PruneEvidence(t.Context(), e.actor.Principal, cmd)
	}

	// Nothing is old enough yet.
	n, err := prune(application.PruneEvidence{})
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)

	e.clock.advance(application.DefaultEvidenceRetention() + time.Hour)
	before := e.store.snapshot()
	n, err = prune(application.PruneEvidence{Limit: 1})
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	n, err = prune(application.PruneEvidence{})
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	for _, id := range []string{"b", "c"} {
		ev := k.evidence(id)
		c.Assert(ev.Body, qt.Equals, "", qt.Commentf(id))
		c.Assert(ev.Attributes, qt.HasLen, 0, qt.Commentf(id))
		c.Assert(ev.ContentRemovedAt.IsZero(), qt.IsFalse, qt.Commentf(id))
		c.Assert(ev.Title, qt.Equals, "Task "+id)
		c.Assert(ev.Fingerprint, qt.Equals, before.collection.evidence[ev.ID].Fingerprint)
		c.Assert(ev.Revision, qt.Equals, before.collection.evidence[ev.ID].Revision)
	}
	c.Assert(k.evidence("a").Body, qt.Equals, "Body of Task a")
	n, err = prune(application.PruneEvidence{})
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)
	// Tasks and provenance are untouched.
	after := e.store.snapshot()
	c.Assert(after.tasks, qt.CmpEquals(cmpDomain), before.tasks)
	c.Assert(after.edges, qt.CmpEquals(cmpDomain), before.edges)
	c.Assert(after.tasks[accepted.Task().ID()].Record().Details, qt.Equals, "Body of Task c")

	// Read again: c is unchanged and stays cleared; b changed and is
	// stored whole, and its dismissal holds.
	k.put("b", "Task b, edited", 40)
	got := k.ok(run{resync: true})
	c.Assert(got.material(), qt.DeepEquals, []contract.Change{contract.ChangeChanged})
	c.Assert(k.evidence("c").Body, qt.Equals, "")
	b := k.evidence("b")
	c.Assert(b.Body, qt.Equals, "Body of Task b, edited")
	c.Assert(b.ContentRemovedAt.IsZero(), qt.IsTrue)
	dismissed, _ := k.proposal("b")
	c.Assert(dismissed.State(), qt.Equals, domain.ProposalDismissed)

	for name, cmd := range map[string]application.PruneEvidence{
		"negative retention": {Retention: -time.Hour},
		"negative limit":     {Limit: -1},
		"limit too large":    {Limit: application.MaxEvidencePerPrune + 1},
	} {
		_, err = prune(cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf(name))
	}
	_, err = e.svc.PruneEvidence(t.Context(), e.actor.Principal, application.PruneEvidence{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.PruneEvidence(t.Context(), e.principal(), application.PruneEvidence{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestGatherDropsThePageIfTheOwnerExcludedItInFlight(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check login").Task()
	k := e.collect(e.addSource(domain.OrganizationID{}, domain.EngineAPI), fake.Config{})
	k.put("a", "Check login", 1)
	k.beforeCommit = func() {
		_, err := e.svc.SetAssistance(c.Context(), e.actor, application.SetAssistance{
			Workspace: e.ws, Key: e.key(), Excluded: []string{"source/" + k.conn.ID().String()},
		})
		c.Assert(err, qt.IsNil)
	}
	got := k.scan(run{gather: task.ID()})
	c.Assert(got.err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(e.store.snapshot().collection.evidence, qt.HasLen, 0)
	c.Assert(k.source.Requests(), qt.Equals, 1)
	c.Assert(k.ok(run{}).changes, qt.HasLen, 1)
}

func TestUndoOfCaptureDropsTheInFlightPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check login").Task()
	k := e.collect(e.addSource(domain.OrganizationID{}, domain.EngineAPI), fake.Config{})
	k.put("a", "Check login", 1)
	k.beforeCommit = func() { e.deleteTask(task) }
	got := k.scan(run{gather: task.ID()})
	c.Assert(got.err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(e.store.snapshot().collection.evidence, qt.HasLen, 0)
	c.Assert(k.scan(run{gather: task.ID()}).err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(k.source.Requests(), qt.Equals, 1)
	_, err := e.svc.GatherSources(c.Context(), e.actor, e.ws, task.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.AssistScopes(c.Context(), e.actor, e.ws, task.ID(), domain.ScopeWrite)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.CollectionGuide(c.Context(), e.actor, e.ws, task.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.GuideRoutes(c.Context(), e.actor, e.ws, task.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}
