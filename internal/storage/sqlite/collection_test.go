package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// The tables of source collection.
var collectionTables = []string{
	"capture_proposals", "source_evidence", "source_evidence_revisions", "source_evidence_versions", "source_progress",
}

// collectionEnv is a store with Acme's source connection and a fake
// source behind it.
type collectionEnv struct {
	*provenanceEnv
	conn     domain.SourceConnection
	account  string
	resource string
	source   *fake.Source
	access   contract.Access
	at       int
}

func newCollectionEnv(c *qt.C, cfg fake.Config) *collectionEnv {
	c.Helper()
	return collectionWithProvenance(c, newProvenanceEnv(c), cfg)
}

func collectionWithProvenance(c *qt.C, original *provenanceEnv, cfg fake.Config) *collectionEnv {
	c.Helper()
	e := &collectionEnv{provenanceEnv: original}
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	e.conn = r.acmeConn
	rec := e.conn.Record()
	e.account, e.resource = rec.Account, rec.Resources[0]
	// The fake is the adapter that acquisition routing finds for the
	// connection's profile.
	cfg.Engine, cfg.Provider = r.acmeProfile.Engine(), rec.Provider
	e.source = fake.New(cfg)
	m := e.source.Manifest()
	e.access = contract.Access{Engine: m.Engine, Capability: m.Capabilities[0]}
	return e
}

func sourceMinute(n int) time.Time {
	return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute)
}

func (e *collectionEnv) put(id, title string, at int) {
	e.source.Put(e.account, e.resource, fake.Object{ID: id, Title: title, Body: "Body of " + title, At: sourceMinute(at)})
}

func (e *collectionEnv) position(c *qt.C) contract.Progress {
	c.Helper()
	p, err := e.svc.SourcePosition(bounded(c), e.owner.Principal, e.ws, e.conn.ID(), e.resource)
	c.Assert(err, qt.IsNil)
	return p
}

// scan runs one incremental scan of the fake source through the
// collector and returns the changes of its pages.
func (e *collectionEnv) scan(c *qt.C) []application.EvidenceChange {
	c.Helper()
	return e.run(c, e.job())
}

// resync runs one full scan of the fake source, as [collectionEnv.scan]
// runs an incremental one.
func (e *collectionEnv) resync(c *qt.C) []application.EvidenceChange {
	c.Helper()
	j := e.job()
	j.Resync = true
	return e.run(c, j)
}

func (e *collectionEnv) job() collector.Job {
	return collector.Job{Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability}
}

// run runs the job and checks that the position the last commit returned
// is the one the store holds.
func (e *collectionEnv) run(c *qt.C, j collector.Job) []application.EvidenceChange {
	c.Helper()
	e.at += 10
	adapters, err := contract.NewRegistry(e.source)
	c.Assert(err, qt.IsNil)
	col, err := collector.New(collector.Config{
		Core: e.svc, Adapters: adapters, Owner: e.owner, Clock: clockAt(sourceMinute(e.at)), PageLimit: 2,
	})
	c.Assert(err, qt.IsNil)
	res, err := col.Scan(bounded(c), j)
	c.Assert(err, qt.IsNil)
	c.Assert(res.InFlight, qt.IsFalse)
	c.Assert(res.Pages, qt.Not(qt.HasLen), 0)
	same(c, e.position(c), res.Pages[len(res.Pages)-1].Progress)
	return res.Changes
}

// clockAt is a clock that tells one time.
type clockAt time.Time

func (a clockAt) Now() time.Time { return time.Time(a) }

func (e *collectionEnv) proposals(c *qt.C, states ...domain.ProposalState) []application.ProposalView {
	c.Helper()
	page, err := e.svc.ListProposals(bounded(c), e.owner, application.ListProposals{Workspace: e.ws, States: states})
	c.Assert(err, qt.IsNil)
	return page.Proposals
}

// titlesOf returns the titles of the proposals' evidence, sorted: two
// proposals of one page have the same creation time, and their IDs decide
// their order in a list.
func titlesOf(views []application.ProposalView) []string {
	out := make([]string, len(views))
	for i := range views {
		out[i] = views[i].Evidence.Title
	}
	slices.Sort(out)
	return out
}

// titled returns the proposal whose evidence has the title.
func titled(c *qt.C, views []application.ProposalView, title string) domain.CaptureProposal {
	c.Helper()
	for i := range views {
		if views[i].Evidence.Title == title {
			return views[i].Proposal
		}
	}
	c.Fatalf("no proposal titled %q", title)
	return domain.CaptureProposal{}
}

// The store keeps a collection as the command layer wrote it: positions,
// evidence with every member, the versions seen and the proposals, in the
// order of the lists.
func TestCollectionRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		e.put(id, "Task "+id, i+1)
	}
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 3)
	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"Task a", "Task b", "Task c"})

	pos := e.position(c)
	c.Assert(pos.Scanning, qt.IsFalse)
	c.Assert(pos.Through, qt.Equals, sourceMinute(10))
	c.Assert(pos.Until, qt.Equals, sourceMinute(10))
	c.Assert(pos.Since.IsZero(), qt.IsTrue)
	c.Assert(pos.Full, qt.IsTrue)
	c.Assert(pos.Generation, qt.Equals, int64(1))
	c.Assert(pos.Pages, qt.Equals, 2)
	c.Assert(pos.Cursor, qt.Not(qt.Equals), contract.Cursor(""))

	// A piece of evidence with every member set comes back as it went in.
	rich := contract.Item{
		ExternalID: "rich", Version: "v7", Kind: "issue", Thread: "thread-1",
		URL:   e.source.URLPrefixes(contract.Source{Account: e.account, Resource: e.resource})[0] + "rich",
		Title: "Renew the contract", Body: "Line one\nLine two", BodyTruncated: true, Status: contract.StatusOpen,
		DueDate: "2026-12-24", Author: contract.Party{Name: "Ada Synthetic", Handle: "ada"},
		Participants: []contract.Party{{Handle: "bob"}, {Name: "Carol"}},
		Attributes:   []contract.Attribute{{Name: "label", Value: "legal"}, {Name: "repo", Value: "acme/web"}},
		CreatedAt:    sourceMinute(1), UpdatedAt: sourceMinute(2),
	}
	e.source.PutRaw(e.account, e.resource, rich)
	c.Assert(e.scan(c), qt.HasLen, 1)
	var got application.Evidence
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		ev, found, err := tx.EvidenceOf(ctx, e.ws, e.conn.ID(), "rich")
		c.Assert(found, qt.IsTrue)
		got = ev
		byID, err2 := tx.Evidence(ctx, e.ws, ev.ID)
		c.Assert(err2, qt.IsNil)
		same(c, byID, ev)
		seen, err3 := tx.EvidenceVersionSeen(ctx, e.ws, e.conn.ID(), "rich", "v7")
		c.Assert(err3, qt.IsNil)
		c.Assert(seen, qt.IsTrue)
		unseen, err4 := tx.EvidenceVersionSeen(ctx, e.ws, e.conn.ID(), "rich", "v8")
		c.Assert(err4, qt.IsNil)
		c.Assert(unseen, qt.IsFalse)
		return err
	})
	c.Assert(err, qt.IsNil)
	c.Assert(got.Thread, qt.Equals, "thread-1")
	c.Assert(got.DueDate, qt.Equals, "2026-12-24")
	c.Assert(got.BodyTruncated, qt.IsTrue)
	c.Assert(got.Author, qt.Equals, contract.Party{Name: "Ada Synthetic", Handle: "ada"})
	c.Assert(got.Participants, qt.DeepEquals, []contract.Party{{Name: "Carol"}, {Handle: "bob"}})
	c.Assert(got.Attributes, qt.DeepEquals, []contract.Attribute{{Name: "label", Value: "legal"}, {Name: "repo", Value: "acme/web"}})
	c.Assert(got.CreatedAt, qt.Equals, sourceMinute(1))
	c.Assert(got.UpdatedAt, qt.Equals, sourceMinute(2))
	c.Assert(got.Origin, qt.Equals, domain.OrganizationOrigin(e.acme))
	c.Assert(got.State, qt.Equals, application.EvidencePresent)
	c.Assert(got.Fingerprint, qt.Matches, "[0-9a-f]{64}")

	// A due instant instead of a day.
	rich.Version, rich.DueDate, rich.DueAt, rich.UpdatedAt = "v8", "", sourceMinute(600), sourceMinute(3)
	e.source.PutRaw(e.account, e.resource, rich)
	e.scan(c)
	err = e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		ev, _, rerr := tx.EvidenceOf(ctx, e.ws, e.conn.ID(), "rich")
		c.Assert(rerr, qt.IsNil)
		c.Assert(ev.DueAt, qt.Equals, sourceMinute(600))
		c.Assert(ev.DueDate, qt.Equals, "")
		c.Assert(ev.Revision, qt.Equals, domain.Revision(2))
		return nil
	})
	c.Assert(err, qt.IsNil)
}

// Decisions and the purge reach the store: an accepted proposal names its
// task, a dismissed one stays dismissed, and the purge of the task leaves
// the proposal accepted without it.
func TestProposalDecisionsInTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{Mode: fake.ModeWindow})
	for i, id := range []string{"a", "b", "c"} {
		e.put(id, "Task "+id, i+1)
	}
	e.scan(c)
	pending := e.proposals(c)
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, pending, "Task a").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	c.Assert(task.Record().Title, qt.Equals, "Task a")
	c.Assert(task.Organization(), qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme})
	_, err = e.svc.DismissProposal(bounded(c), e.owner, application.DismissProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, pending, "Task b").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	// A decision at a revision the proposal is no longer at conflicts.
	_, err = e.svc.DismissProposal(bounded(c), e.owner, application.DismissProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, pending, "Task b").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"Task c"})
	c.Assert(titlesOf(e.proposals(c, domain.ProposalAccepted, domain.ProposalDismissed)), qt.DeepEquals, []string{"Task a", "Task b"})
	done := e.proposals(c, domain.ProposalAccepted)
	c.Assert(done[0].Proposal.Task(), qt.Equals, task.ID())
	c.Assert(done[0].Organization, qt.Equals, e.acme)

	// The organization's key may process the accepted task: its content
	// is Acme's evidence and it is Acme's task.
	origins, err := e.svc.NoteOrigins(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(origins.OrganizationKeyEligible(e.acme), qt.IsTrue)
	c.Assert(origins.OrganizationKeyEligible(e.beta), qt.IsFalse)

	// Reprocessing: an edit, a full scan and a deletion change neither
	// decision, and the pages make no second proposal.
	e.put("a", "Task a, edited", 11)
	e.put("b", "Task b, edited", 12)
	e.scan(c)
	e.source.Delete(e.account, e.resource, "b", sourceMinute(30))
	e.resync(c)
	c.Assert(column[string](c, e.f.raw(), `SELECT state || ':' || revision FROM capture_proposals ORDER BY state`),
		qt.DeepEquals, []string{"accepted:2", "dismissed:2", "pending:1"})
	c.Assert(column[string](c, e.f.raw(), `SELECT state FROM source_evidence WHERE external_id = 'b'`), qt.DeepEquals,
		[]string{"missing"})

	deleted := e.transition(c, task.ID(), task.Revision(), domain.ActionDelete)
	c.Assert(deleted.Record().DeletedAt.IsZero(), qt.IsFalse)
	e.f.clock.advance(application.DefaultRetention())
	purged, err := e.svc.PurgeDeleted(bounded(c), e.owner.Principal, application.DefaultRetention())
	c.Assert(err, qt.IsNil)
	c.Assert(purged.Tasks, qt.Equals, 1)
	kept := e.proposals(c, domain.ProposalAccepted)
	c.Assert(kept, qt.HasLen, 1)
	c.Assert(kept[0].Proposal.Task().IsZero(), qt.IsTrue)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM source_origins`), qt.DeepEquals, []int{0})
}

func TestProposalSourceMatchInTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("issue", "Release maintenance", 1)
	e.scan(c)
	original := e.proposals(c)[0]
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: original.Proposal.ID(), ExpectedRevision: original.Proposal.Revision(),
	})
	c.Assert(err, qt.IsNil)
	originalTask := accepted.Task()
	done, err := e.svc.TransitionTask(bounded(c), e.owner, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: originalTask.ID(), ExpectedRevision: originalTask.Revision(),
		Transition: domain.Transition{Action: domain.ActionComplete},
	})
	c.Assert(err, qt.IsNil)
	e.source.Put(e.account, e.resource, fake.Object{
		ID: "repeat", Title: "A follow-up message", At: sourceMinute(11),
		Body: "Details in [the original issue](" + original.Evidence.URL + ")",
	})
	e.put("unrelated", "Release maintenance", 12)
	e.scan(c)
	var linked application.ProposalView
	for _, proposal := range e.proposals(c) {
		if proposal.Evidence.ExternalID == "repeat" {
			linked = proposal
			continue
		}
		c.Assert(proposal.MatchingTask.ID().IsZero(), qt.IsTrue)
	}
	c.Assert(linked.MatchingTask.ID(), qt.Equals, originalTask.ID())
	c.Assert(linked.MatchingTask.Revision(), qt.Equals, done.Task().Revision())
	c.Assert(linked.MatchingTask.Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(linked.Proposal.State(), qt.Equals, domain.ProposalPending)

	_, err = e.svc.AssignTaskOrganization(bounded(c), e.owner, application.AssignTaskOrganization{
		Workspace: e.ws, Key: e.f.key(), ID: originalTask.ID(), ExpectedRevision: done.Task().Revision(),
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta},
	})
	c.Assert(err, qt.IsNil)
	for _, proposal := range e.proposals(c) {
		c.Assert(proposal.MatchingTask.ID().IsZero(), qt.IsTrue)
	}
}

// The store refuses what the port says it refuses.
func TestCollectionConstraints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("a", "Task a", 1)
	e.scan(c)
	err := e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
		ev, _, err := tx.EvidenceOf(ctx, e.ws, e.conn.ID(), "a")
		c.Assert(err, qt.IsNil)
		// A second piece of evidence of the same object.
		twin := ev
		u, err := e.f.ids.NewUUID()
		c.Assert(err, qt.IsNil)
		twin.ID, err = domain.EvidenceIDFrom(u)
		c.Assert(err, qt.IsNil)
		c.Assert(tx.SaveEvidence(ctx, twin), qt.ErrorIs, application.ErrDuplicate)
		// A version on record is recorded once.
		c.Assert(tx.RecordEvidenceVersion(ctx, e.ws, e.conn.ID(), "a", ev.Version, sourceMinute(99)), qt.IsNil)

		p, found, err := tx.ProposalByKey(ctx, e.ws, domain.NewTaskDedupeKey(e.conn.ID(), "a"))
		c.Assert(err, qt.IsNil)
		c.Assert(found, qt.IsTrue)
		u, err = e.f.ids.NewUUID()
		c.Assert(err, qt.IsNil)
		id, err := domain.ProposalIDFrom(u)
		c.Assert(err, qt.IsNil)
		twinProposal, err := domain.ProposeNewTask(domain.NewCaptureProposal{
			ID: id, WorkspaceID: e.ws, Evidence: ev.ID, EvidenceRevision: 1, DedupeKey: p.Record().DedupeKey, At: sourceMinute(1),
		})
		c.Assert(err, qt.IsNil)
		c.Assert(tx.InsertProposal(ctx, twinProposal), qt.ErrorIs, application.ErrDuplicate)
		c.Assert(tx.InsertProposal(ctx, p), qt.ErrorIs, application.ErrDuplicate)
		next, changed := p.Follow(2, "", sourceMinute(2))
		c.Assert(changed, qt.IsTrue)
		c.Assert(tx.UpdateProposal(ctx, next, 7), qt.ErrorIs, application.ErrRevisionConflict)

		_, err = tx.Evidence(ctx, e.ws, twin.ID)
		c.Assert(err, qt.ErrorIs, application.ErrNotFound)
		_, err = tx.Proposal(ctx, e.ws, id)
		c.Assert(err, qt.ErrorIs, application.ErrNotFound)
		_, found, err = tx.ProposalByKey(ctx, e.ws, "new_task:none")
		c.Assert(err, qt.IsNil)
		c.Assert(found, qt.IsFalse)
		_, found, err = tx.EvidenceOf(ctx, e.ws, e.conn.ID(), "never")
		c.Assert(err, qt.IsNil)
		c.Assert(found, qt.IsFalse)
		never, err := tx.SourceProgress(ctx, e.ws, e.conn.ID(), "never selected")
		c.Assert(err, qt.IsNil)
		c.Assert(never, qt.Equals, contract.Progress{})
		conns, err := tx.SourceConnections(ctx, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(conns, qt.HasLen, 2)
		return nil
	})
	c.Assert(err, qt.IsNil)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM source_evidence_versions`), qt.DeepEquals, []int{1})
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM capture_proposals`), qt.DeepEquals, []int{1})
}

// An export holds the collection, and a restore of a backup brings back
// exactly it: the same rows, read back through every check, so the next
// scan reads on from the same position and proposes nothing again.
func TestExportAndRestoreKeepTheCollection(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		e.put(id, "Task "+id, i+1)
	}
	e.scan(c)
	pending := e.proposals(c)
	_, err := e.svc.DismissProposal(bounded(c), e.owner, application.DismissProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, pending, "Task c").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, pending, "Task b").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)

	_, want := export(c, e.s)
	c.Assert(want.Tables["source_evidence"].Rows, qt.Equals, 3)
	c.Assert(want.Tables["source_evidence_revisions"].Rows, qt.Equals, 3)
	c.Assert(want.Tables["source_evidence_versions"].Rows, qt.Equals, 3)
	c.Assert(want.Tables["capture_proposals"].Rows, qt.Equals, 3)
	c.Assert(want.Tables["source_progress"].Rows, qt.Equals, 1)
	position := e.position(c)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	_, err = e.s.Backup(bounded(c), backup)
	c.Assert(err, qt.IsNil)
	// What happens after the backup is not in it.
	e.put("d", "Task d", 11)
	e.scan(c)
	c.Assert(e.s.Close(), qt.IsNil)

	r, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	for _, table := range collectionTables {
		c.Assert(r.Manifest.Tables[table], qt.Equals, want.Tables[table], qt.Commentf("%s", table))
	}
	c.Assert(r.Manifest.Tables, qt.DeepEquals, want.Tables)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	same(c, e.position(c), position)
	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"Task a"})
	c.Assert(titlesOf(e.proposals(c, domain.ProposalDismissed)), qt.DeepEquals, []string{"Task c"})

	// The scan after the restore reads on: it finds the one new object
	// and proposes nothing that was decided.
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	c.Assert(changes[0].Change, qt.Equals, contract.ChangeNew)
	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"Task a", "Task d"})
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM capture_proposals`), qt.DeepEquals, []int{4})
}

// The store's retention query skips the evidence of a pending proposal
// and evidence it cleared before, and a cleared piece reads back with its
// identity and fingerprint.
func TestPruneEvidenceInTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{Mode: fake.ModeWindow})
	for i, id := range []string{"a", "b"} {
		e.put(id, "Task "+id, i+1)
	}
	e.scan(c)
	_, err := e.svc.DismissProposal(bounded(c), e.owner, application.DismissProposal{
		Workspace: e.ws, Key: e.f.key(), ID: titled(c, e.proposals(c), "Task b").ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	held := func(id string) application.Evidence {
		var out application.Evidence
		err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
			ev, found, rerr := tx.EvidenceOf(ctx, e.ws, e.conn.ID(), id)
			c.Assert(found, qt.IsTrue)
			out = ev
			return rerr
		})
		c.Assert(err, qt.IsNil)
		return out
	}
	before := held("b")
	e.f.clock.advance(application.DefaultEvidenceRetention() + time.Hour)
	for _, want := range []int{1, 0} {
		n, err := e.svc.PruneEvidence(bounded(c), e.owner.Principal, application.PruneEvidence{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(n, qt.Equals, want)
	}
	b := held("b")
	c.Assert(b.Body, qt.Equals, "")
	c.Assert(b.ContentRemovedAt.IsZero(), qt.IsFalse)
	c.Assert(b.ID, qt.Equals, before.ID)
	c.Assert(b.Fingerprint, qt.Equals, before.Fingerprint)
	c.Assert(held("a").Body, qt.Equals, "Body of Task a")
}
