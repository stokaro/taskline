package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// proposalFixture holds the IDs a proposal test uses.
type proposalFixture struct {
	id   domain.ProposalID
	ws   domain.WorkspaceID
	ev   domain.EvidenceID
	task domain.TaskID
	by   domain.PrincipalID
}

func proposalIDs(c *qt.C) proposalFixture {
	c.Helper()
	var (
		f   proposalFixture
		err error
	)
	f.id, err = domain.ParseProposalID("9a000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	f.ws, err = domain.ParseWorkspaceID("9b000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	f.ev, err = domain.ParseEvidenceID("9c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	f.task, err = domain.ParseTaskID("9d000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	f.by, err = domain.ParsePrincipalID("9e000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	return f
}

func proposed(c *qt.C) domain.CaptureProposal {
	c.Helper()
	f := proposalIDs(c)
	id, ws, ev := f.id, f.ws, f.ev
	p, err := domain.ProposeNewTask(domain.NewCaptureProposal{
		ID: id, WorkspaceID: ws, Evidence: ev, EvidenceRevision: 1, DedupeKey: "new_task:k", At: at(0),
	})
	c.Assert(err, qt.IsNil)
	return p
}

func at(minutes int) time.Time {
	return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(minutes) * time.Minute)
}

func TestProposeNewTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := proposalIDs(c)
	id, ws, ev := f.id, f.ws, f.ev
	p := proposed(c)
	c.Assert(p.Record(), qt.Equals, domain.CaptureProposalRecord{
		ID: id, WorkspaceID: ws, Revision: 1, Kind: domain.ProposalNewTask, Evidence: ev, EvidenceRevision: 1,
		State: domain.ProposalPending, DedupeKey: "new_task:k", CreatedAt: at(0), UpdatedAt: at(0),
	})
	c.Assert(p.ID(), qt.Equals, id)
	c.Assert(p.WorkspaceID(), qt.Equals, ws)
	c.Assert(p.Evidence(), qt.Equals, ev)
	c.Assert(p.State(), qt.Equals, domain.ProposalPending)
	c.Assert(p.Task().IsZero(), qt.IsTrue)

	valid := domain.NewCaptureProposal{ID: id, WorkspaceID: ws, Evidence: ev, EvidenceRevision: 1, DedupeKey: "k", At: at(0)}
	for name, change := range map[string]func(*domain.NewCaptureProposal){
		"no ID":            func(in *domain.NewCaptureProposal) { in.ID = domain.ProposalID{} },
		"no workspace":     func(in *domain.NewCaptureProposal) { in.WorkspaceID = domain.WorkspaceID{} },
		"no evidence":      func(in *domain.NewCaptureProposal) { in.Evidence = domain.EvidenceID{} },
		"no revision":      func(in *domain.NewCaptureProposal) { in.EvidenceRevision = 0 },
		"no key":           func(in *domain.NewCaptureProposal) { in.DedupeKey = "" },
		"a key too long":   func(in *domain.NewCaptureProposal) { in.DedupeKey = strings.Repeat("k", domain.MaxDedupeKeyLength+1) },
		"no creation time": func(in *domain.NewCaptureProposal) { in.At = time.Time{} },
	} {
		in := valid
		change(&in)
		_, err := domain.ProposeNewTask(in)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf(name))
	}
	edge := valid
	edge.DedupeKey = strings.Repeat("k", domain.MaxDedupeKeyLength)
	_, err := domain.ProposeNewTask(edge)
	c.Assert(err, qt.IsNil)
}

// The key names the object in its connection, never a version, and
// cannot be made to collide by an ID that looks like part of a key.
func TestNewTaskDedupeKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	conn, err := domain.ParseSourceConnectionID("5c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	other, err := domain.ParseSourceConnectionID("5c000000-0000-4000-8000-000000000002")
	c.Assert(err, qt.IsNil)
	key := domain.NewTaskDedupeKey(conn, "issue/7")
	c.Assert(key, qt.Matches, `new_task:5c000000-0000-4000-8000-000000000001:[0-9a-f]{64}`)
	c.Assert(len(key) <= domain.MaxDedupeKeyLength, qt.IsTrue)
	c.Assert(domain.NewTaskDedupeKey(conn, "issue/7"), qt.Equals, key)
	c.Assert(domain.NewTaskDedupeKey(conn, "issue/8"), qt.Not(qt.Equals), key)
	c.Assert(domain.NewTaskDedupeKey(other, "issue/7"), qt.Not(qt.Equals), key)
	long := domain.NewTaskDedupeKey(conn, strings.Repeat("x", 500))
	c.Assert(len(long), qt.Equals, len(key))
}

func TestProposalDecisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := proposalIDs(c)
	task, by := f.task, f.by
	p := proposed(c)

	accepted, err := p.Accept(task, at(5), by)
	c.Assert(err, qt.IsNil)
	r := accepted.Record()
	c.Assert(r.State, qt.Equals, domain.ProposalAccepted)
	c.Assert(r.Revision, qt.Equals, domain.Revision(2))
	c.Assert(r.Task, qt.Equals, task)
	c.Assert(accepted.Task(), qt.Equals, task)
	c.Assert(r.DecidedAt, qt.Equals, at(5))
	c.Assert(r.UpdatedAt, qt.Equals, at(5))
	c.Assert(r.DecidedBy, qt.Equals, by)
	c.Assert(r.CreatedAt, qt.Equals, at(0))

	dismissed, err := p.Dismiss(at(6), by)
	c.Assert(err, qt.IsNil)
	r = dismissed.Record()
	c.Assert(r.State, qt.Equals, domain.ProposalDismissed)
	c.Assert(r.Revision, qt.Equals, domain.Revision(2))
	c.Assert(r.Task.IsZero(), qt.IsTrue)
	c.Assert(r.DecidedAt, qt.Equals, at(6))
	c.Assert(r.DecidedBy, qt.Equals, by)

	// Only a pending proposal is decided, and a decision names who made
	// it and, for an acceptance, the task.
	superseded, _ := p.Follow(1, domain.SupersededClosed, at(7))
	for _, decided := range []domain.CaptureProposal{accepted, dismissed, superseded} {
		_, refused := decided.Accept(task, at(9), by)
		c.Assert(refused, qt.ErrorMatches, "state: a proposal that is .* cannot be accepted")
		c.Assert(refused, qt.ErrorIs, domain.ErrValidation)
		_, refused = decided.Dismiss(at(9), by)
		c.Assert(refused, qt.ErrorMatches, "state: a proposal that is .* cannot be dismissed")
	}
	_, err = p.Accept(domain.TaskID{}, at(5), by)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = p.Accept(task, at(5), domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = p.Dismiss(at(5), domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	// The value the decision was taken on is not changed.
	c.Assert(p.State(), qt.Equals, domain.ProposalPending)
	c.Assert(p.Revision(), qt.Equals, domain.Revision(1))
}

// A pending proposal follows its evidence; a decision never does.
func TestProposalFollow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := proposalIDs(c)
	task, by := f.task, f.by
	p := proposed(c)

	same, changed := p.Follow(1, "", at(1))
	c.Assert(changed, qt.IsFalse)
	c.Assert(same, qt.Equals, p)

	moved, changed := p.Follow(2, "", at(2))
	c.Assert(changed, qt.IsTrue)
	c.Assert(moved.Record().EvidenceRevision, qt.Equals, domain.Revision(2))
	c.Assert(moved.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(moved.State(), qt.Equals, domain.ProposalPending)
	c.Assert(moved.Record().UpdatedAt, qt.Equals, at(2))

	for _, reason := range domain.SupersededReasons() {
		gone, superseded := moved.Follow(3, reason, at(3))
		c.Assert(superseded, qt.IsTrue)
		c.Assert(gone.State(), qt.Equals, domain.ProposalSuperseded)
		c.Assert(gone.Record().Superseded, qt.Equals, reason)
		c.Assert(gone.Revision(), qt.Equals, domain.Revision(3))
		// The same word of the source again changes nothing.
		again, repeated := gone.Follow(3, reason, at(4))
		c.Assert(repeated, qt.IsFalse)
		c.Assert(again, qt.Equals, gone)
		// The object asks for something again.
		back, reopened := gone.Follow(4, "", at(5))
		c.Assert(reopened, qt.IsTrue)
		c.Assert(back.State(), qt.Equals, domain.ProposalPending)
		c.Assert(back.Record().Superseded, qt.Equals, domain.SupersededReason(""))
		c.Assert(back.Revision(), qt.Equals, domain.Revision(4))
	}
	// A superseded proposal whose reason changes moves too.
	closed, _ := p.Follow(1, domain.SupersededClosed, at(1))
	deleted, changed := closed.Follow(2, domain.SupersededDeleted, at(2))
	c.Assert(changed, qt.IsTrue)
	c.Assert(deleted.Record().Superseded, qt.Equals, domain.SupersededDeleted)
	// Superseding a pending proposal at the same evidence revision is a
	// change as well.
	c.Assert(closed.State(), qt.Equals, domain.ProposalSuperseded)

	accepted, err := p.Accept(task, at(1), by)
	c.Assert(err, qt.IsNil)
	dismissed, err := p.Dismiss(at(1), by)
	c.Assert(err, qt.IsNil)
	for _, decided := range []domain.CaptureProposal{accepted, dismissed} {
		for _, reason := range append(domain.SupersededReasons(), "") {
			same, changed := decided.Follow(9, reason, at(9))
			c.Assert(changed, qt.IsFalse)
			c.Assert(same, qt.Equals, decided)
		}
	}
}

func TestRestoreCaptureProposal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := proposalIDs(c)
	task, by := f.task, f.by
	p := proposed(c)
	accepted, err := p.Accept(task, at(1), by)
	c.Assert(err, qt.IsNil)
	dismissed, err := p.Dismiss(at(1), by)
	c.Assert(err, qt.IsNil)
	superseded, _ := p.Follow(2, domain.SupersededMissing, at(1))
	for _, valid := range []domain.CaptureProposal{p, accepted, dismissed, superseded} {
		restored, rerr := domain.RestoreCaptureProposal(valid.Record())
		c.Assert(rerr, qt.IsNil)
		c.Assert(restored, qt.Equals, valid)
	}
	// An accepted proposal whose task was purged names none.
	purged := accepted.Record()
	purged.Task = domain.TaskID{}
	_, err = domain.RestoreCaptureProposal(purged)
	c.Assert(err, qt.IsNil)
	// Instants come back as the store keeps them.
	local := accepted.Record()
	local.DecidedAt = local.DecidedAt.In(time.FixedZone("CET", 3600))
	restored, err := domain.RestoreCaptureProposal(local)
	c.Assert(err, qt.IsNil)
	c.Assert(restored.Record().DecidedAt, qt.Equals, at(1))

	for name, tc := range map[string]struct {
		base   domain.CaptureProposal
		change func(*domain.CaptureProposalRecord)
	}{
		"unknown state":              {p, func(r *domain.CaptureProposalRecord) { r.State = "maybe" }},
		"unknown kind":               {p, func(r *domain.CaptureProposalRecord) { r.Kind = "add_link" }},
		"revision 0":                 {p, func(r *domain.CaptureProposalRecord) { r.Revision = 0 }},
		"no update time":             {p, func(r *domain.CaptureProposalRecord) { r.UpdatedAt = time.Time{} }},
		"pending with a reason":      {p, func(r *domain.CaptureProposalRecord) { r.Superseded = domain.SupersededClosed }},
		"pending with a task":        {p, func(r *domain.CaptureProposalRecord) { r.Task = task }},
		"pending with a decision":    {p, func(r *domain.CaptureProposalRecord) { r.DecidedAt, r.DecidedBy = at(1), by }},
		"pending decided by someone": {p, func(r *domain.CaptureProposalRecord) { r.DecidedBy = by }},
		"superseded without reason":  {superseded, func(r *domain.CaptureProposalRecord) { r.Superseded = "" }},
		"superseded, unknown reason": {superseded, func(r *domain.CaptureProposalRecord) { r.Superseded = "source_moved" }},
		"superseded with a task":     {superseded, func(r *domain.CaptureProposalRecord) { r.Task = task }},
		"accepted without a time":    {accepted, func(r *domain.CaptureProposalRecord) { r.DecidedAt = time.Time{} }},
		"accepted by nobody":         {accepted, func(r *domain.CaptureProposalRecord) { r.DecidedBy = domain.PrincipalID{} }},
		"accepted with a reason":     {accepted, func(r *domain.CaptureProposalRecord) { r.Superseded = domain.SupersededClosed }},
		"dismissed with a task":      {dismissed, func(r *domain.CaptureProposalRecord) { r.Task = task }},
		"dismissed without decision": {dismissed, func(r *domain.CaptureProposalRecord) {
			r.DecidedAt, r.DecidedBy = time.Time{}, domain.PrincipalID{}
		}},
	} {
		r := tc.base.Record()
		tc.change(&r)
		_, err := domain.RestoreCaptureProposal(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf(name))
		c.Assert(err, qt.ErrorMatches, "restore capture proposal 9a000000-0000-4000-8000-000000000001: .*", qt.Commentf(name))
	}
	c.Assert(domain.ProposalKinds(), qt.DeepEquals, []domain.ProposalKind{"new_task"})
	c.Assert(domain.ProposalStates(), qt.DeepEquals, []domain.ProposalState{"pending", "accepted", "dismissed", "superseded"})
	c.Assert(domain.SupersededReasons(), qt.DeepEquals, []domain.SupersededReason{"source_closed", "source_deleted", "source_missing"})
}

func TestEvidenceAndProposalIDs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const canonical = "9a000000-0000-4000-8000-00000000000a"
	ev, err := domain.ParseEvidenceID(canonical)
	c.Assert(err, qt.IsNil)
	c.Assert(ev.String(), qt.Equals, canonical)
	again, err := domain.EvidenceIDFrom(ev.UUID())
	c.Assert(err, qt.IsNil)
	c.Assert(again, qt.Equals, ev)
	p, err := domain.ParseProposalID(canonical)
	c.Assert(err, qt.IsNil)
	fromUUID, err := domain.ProposalIDFrom(p.UUID())
	c.Assert(err, qt.IsNil)
	c.Assert(fromUUID, qt.Equals, p)
	_, err = domain.ParseEvidenceID("9A000000-0000-4000-8000-00000000000A")
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	_, err = domain.ParseProposalID("not an id")
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
}
