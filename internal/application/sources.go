package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

// CommandCommitSourcePage is the command type of the audit records that
// [Service.CommitSourcePage] writes. No client can send it.
const CommandCommitSourcePage = "sources.commit_page"

// KindProposal is the entity kind of a capture proposal in the change
// feed and in audit records.
const KindProposal = "proposal"

// EffectEvidenceChanged is the kind of the durable work entry that every
// material change of a piece of evidence queues: the invalidation record
// that later interpretation reads (docs/refresh-and-reconciliation.md
// §4). Its deduplication key names the evidence and its revision, so one
// revision queues one entry however often it is read, and evidence that
// did not change queues none.
const EffectEvidenceChanged = "source.evidence_changed"

// MaxMissingPerCommit is the most pieces of evidence one commit marks
// missing at the end of a full scan. The rest stay unlisted and are
// marked by the next full scan.
const MaxMissingPerCommit = 1000

// ErrSourceMoved classifies a commit whose position is no longer the one
// the store holds: another run moved it. The collector drops the page and
// reads the position again; the page is read again from there.
var ErrSourceMoved = errx.NewSentinel("the source position moved", ErrRevisionConflict)

// MoveSourceProgress asks to move the position of the collection of a
// connection's resource without a page: to begin a scan, to start again
// after an expired cursor or to resynchronize ([contract.Progress]).
type MoveSourceProgress struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	// From is the position the caller read; To is the one it moves to.
	From contract.Progress
	To   contract.Progress
}

// MoveSourceProgress stores the position To when the store still holds
// From, and fails with an error classified [ErrSourceMoved] otherwise, so
// two runs never both begin a scan of one resource. The core runs it as
// the system for the owner; the resource must be one the connection
// selects.
func (s *Service) MoveSourceProgress(ctx context.Context, owner domain.PrincipalID, cmd MoveSourceProgress) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := sourceOf(ctx, tx, owner, cmd.Workspace, cmd.Connection, cmd.Resource); err != nil {
			return err
		}
		if err := requirePosition(ctx, tx, cmd.Workspace, cmd.Connection, cmd.Resource, cmd.From); err != nil {
			return err
		}
		return tx.SaveSourceProgress(ctx, cmd.Workspace, cmd.Connection, cmd.Resource, storedProgress(cmd.To), s.now())
	})
}

// SourcePosition returns the position of the collection of the
// connection's resource as the store holds it: the zero Progress for a
// resource that was never collected. The core reads it as the system for
// the owner before it begins or resumes a scan.
func (s *Service) SourcePosition(
	ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string,
) (contract.Progress, error) {
	var out contract.Progress
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := sourceOf(ctx, tx, owner, ws, id, resource); err != nil {
			return err
		}
		p, err := tx.SourceProgress(ctx, ws, id, resource)
		out = p
		return err
	})
	if err != nil {
		return contract.Progress{}, err
	}
	return out, nil
}

// sourceOf returns the connection when owner is a member of its
// workspace and it selects the resource.
func sourceOf(
	ctx context.Context, tx ReadTx, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string,
) (domain.SourceConnection, error) {
	ok, err := tx.IsMember(ctx, ws, owner)
	if err != nil {
		return domain.SourceConnection{}, err
	}
	if !ok {
		return domain.SourceConnection{}, errNotFound("workspace")
	}
	conn, err := tx.SourceConnection(ctx, ws, id)
	if err != nil {
		return domain.SourceConnection{}, err
	}
	if !conn.Selects(resource) {
		return domain.SourceConnection{}, domain.Invalid("resource", domain.ReasonInvalidValue,
			"the source connection does not select the resource "+strconv.Quote(resource))
	}
	return conn, nil
}

// requirePosition fails with [ErrSourceMoved] unless the store holds the
// position.
func requirePosition(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, want contract.Progress,
) error {
	held, err := tx.SourceProgress(ctx, ws, c, resource)
	if err != nil {
		return err
	}
	if !sameProgress(held, want) {
		return errx.Classify(errors.New("the position of "+strconv.Quote(resource)+" in source connection "+c.String()+
			" is no longer the one the page was read from"), ErrSourceMoved)
	}
	return nil
}

// storedProgress returns p with its instants as the store keeps them, so
// a position read back equals the one that was stored.
func storedProgress(p contract.Progress) contract.Progress {
	p.Through, p.Since, p.Until = storedInstant(p.Through), storedInstant(p.Since), storedInstant(p.Until)
	return p
}

func storedInstant(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return domain.Instant(t)
}

// sameProgress reports whether two positions are the same once their
// instants are as the store keeps them.
func sameProgress(a, b contract.Progress) bool {
	a, b = storedProgress(a), storedProgress(b)
	times := a.Through.Equal(b.Through) && a.Since.Equal(b.Since) && a.Until.Equal(b.Until)
	a.Through, a.Since, a.Until = b.Through, b.Since, b.Until
	return times && a == b
}

// CommitSourcePage asks to store one checked page of a source.
type CommitSourcePage struct {
	Remote     *RemoteLease
	GatherTask domain.TaskID
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	// Progress is the position the page was read from: the scan in
	// flight as the store holds it.
	Progress contract.Progress
	// Page is the page as [contract.Check] returned it.
	Page contract.Checked
	// Access is the profile acquisition routing granted for the read, and
	// Manifest the manifest of the adapter that read it. Together they
	// say whether the scan, once whole, shows that an object is gone.
	Access   contract.Access
	Manifest contract.Manifest
}

// EvidenceChange is what one observation of a page, or the end of a full
// scan, did to a piece of evidence.
type EvidenceChange struct {
	// Evidence is the evidence, or zero for an observation that stored
	// none: the tombstone of an object that was never held.
	Evidence   domain.EvidenceID
	ExternalID string
	Change     contract.Change
}

// SourcePage is what [Service.CommitSourcePage] did.
type SourcePage struct {
	// Progress is the position after the page.
	Progress contract.Progress
	// Changes holds one entry per observation, in the page's order, and
	// then one per piece of evidence that the end of the scan marked
	// missing.
	Changes []EvidenceChange
	// MissingTruncated reports that more evidence went missing than one
	// commit marks ([MaxMissingPerCommit]).
	MissingTruncated bool
	// CommitSeq is the workspace's change sequence of the commit, or 0
	// when the page wrote no change record.
	CommitSeq int64
}

// CommitSourcePage stores one page of a source and the position after it
// in one transaction (docs/connectors-and-agents.md §2): the evidence of
// every observation as the connector contract's rules decide
// ([contract.Apply]), the record of seen versions, the proposals that
// follow from material changes, one durable work entry per material
// change ([EffectEvidenceChanged]) and the position
// ([contract.Progress.Commit]). The position therefore never runs ahead
// of the evidence. A crash before the commit leaves the position where it
// was, the page is read again, and what was stored already is dropped as
// a repeat.
//
// The page is stored only when the store still holds the position it was
// read from; otherwise the commit fails with an error classified
// [ErrSourceMoved] and stores nothing. When the page ends a full scan
// whose coverage is complete, the evidence of the resource that the scan
// did not list is marked missing, never erased.
//
// Collection only proposes. New evidence of an object that asks for
// something gets a pending proposal of a new task; evidence of an object
// the source closed, deleted or lost supersedes its pending proposal; a
// decision already made is never touched, so a dismissed proposal stays
// dismissed and an accepted one makes no second task
// ([domain.CaptureProposal.Follow]). A matching event can resolve an
// explicitly configured review. No task is created or changed here.
//
// The core runs it as the system for the owner. A commit that changed a
// proposal or review takes the next change sequence and records the changes
// in the feed with one audit record with the reason
// [ReasonSourceCollected]; one that changed none writes neither.
func (s *Service) CommitSourcePage(ctx context.Context, owner domain.PrincipalID, cmd CommitSourcePage) (SourcePage, error) {
	var (
		out    SourcePage
		commit Commit
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		var failed error
		out, commit, failed = s.commitSourcePage(ctx, tx, owner, cmd)
		return failed
	})
	if err != nil {
		return SourcePage{}, err
	}
	if out.CommitSeq != 0 {
		s.publish(commit)
	}
	return out, nil
}

// commitSourcePage is [Service.CommitSourcePage] within its transaction.
// The commit is zero when the page wrote no change record.
func (s *Service) commitSourcePage(
	ctx context.Context, tx Tx, owner domain.PrincipalID, cmd CommitSourcePage,
) (SourcePage, Commit, error) {
	conn, err := sourceOf(ctx, tx, owner, cmd.Workspace, cmd.Connection, cmd.Resource)
	if err != nil {
		return SourcePage{}, Commit{}, err
	}
	if leaseErr := s.checkRemotePage(ctx, tx, conn, cmd); leaseErr != nil {
		return SourcePage{}, Commit{}, leaseErr
	}
	if guardErr := recheckGatherPage(ctx, tx, cmd); guardErr != nil {
		return SourcePage{}, Commit{}, guardErr
	}
	if !cmd.Progress.Scanning {
		return SourcePage{}, Commit{}, errors.New("a page is committed to a scan in flight; the position has none")
	}
	if moved := requirePosition(ctx, tx, cmd.Workspace, cmd.Connection, cmd.Resource, cmd.Progress); moved != nil {
		return SourcePage{}, Commit{}, moved
	}
	now := s.now()
	c := pageCommit{s: s, tx: tx, conn: conn, cmd: cmd, now: now, next: storedProgress(cmd.Progress.Commit(cmd.Page))}
	if aerr := c.apply(ctx); aerr != nil {
		return SourcePage{}, Commit{}, aerr
	}
	if serr := tx.SaveSourceProgress(ctx, cmd.Workspace, cmd.Connection, cmd.Resource, c.next, now); serr != nil {
		return SourcePage{}, Commit{}, serr
	}
	out := SourcePage{Progress: c.next, Changes: c.changes, MissingTruncated: c.truncated}
	if len(c.touched) == 0 {
		return out, Commit{}, nil
	}
	commit, err := s.commitSystem(ctx, tx, owner, cmd.Workspace, CommandCommitSourcePage, ReasonSourceCollected,
		applied{touched: c.touched, derived: c.derived}, now)
	if err != nil {
		return SourcePage{}, Commit{}, err
	}
	out.CommitSeq = commit.Seq
	return out, commit, nil
}

// pageCommit is the state of one [Service.CommitSourcePage] within its
// transaction.
type pageCommit struct {
	s    *Service
	tx   Tx
	conn domain.SourceConnection
	cmd  CommitSourcePage
	now  time.Time
	flow *flows.Rule
	// next is the position after the page.
	next contract.Progress
	// changes, touched and truncated become the result and the envelope.
	changes   []EvidenceChange
	touched   []AuditEntry
	derived   []Affected
	truncated bool
}

// apply stores what the page's observations do to the evidence, then
// marks the objects an exhaustive scan no longer listed.
func (c *pageCommit) apply(ctx context.Context) error {
	if err := c.loadFlow(ctx); err != nil {
		return err
	}
	for i := range c.cmd.Page.Observations {
		if err := c.observe(ctx, c.cmd.Page.Observations[i]); err != nil {
			return err
		}
	}
	return c.markMissing(ctx)
}

// observe stores what one observation does to the evidence of its object.
func (c *pageCommit) observe(ctx context.Context, obs contract.Observation) error {
	ws, conn := c.cmd.Workspace, c.cmd.Connection
	held, found, err := c.tx.EvidenceOf(ctx, ws, conn, obs.ExternalID)
	if err != nil {
		return err
	}
	var known contract.Known
	if found {
		known = held.Known()
	}
	known.Seen, err = c.tx.EvidenceVersionSeen(ctx, ws, conn, obs.ExternalID, obs.Version)
	if err != nil {
		return err
	}
	_, change := contract.Apply(known, obs)
	if !known.Seen {
		if rerr := c.tx.RecordEvidenceVersion(ctx, ws, conn, obs.ExternalID, obs.Version, c.now); rerr != nil {
			return rerr
		}
	}
	if !found && change != contract.ChangeNew {
		// The tombstone of an object that was never held stores no
		// evidence; its version is on record.
		c.changes = append(c.changes, EvidenceChange{ExternalID: obs.ExternalID, Change: change})
		return nil
	}
	next, err := c.evidenceAfter(held, obs, change)
	if err != nil {
		return err
	}
	c.changes = append(c.changes, EvidenceChange{Evidence: next.ID, ExternalID: obs.ExternalID, Change: change})
	if err := c.store(ctx, next, change); err != nil {
		return err
	}
	return c.resolveReviews(ctx, &held, &next, change)
}

// evidenceAfter returns the evidence after the observation made the
// change to it. Every observation, a repeat included, shows that the scan
// listed the object.
func (c *pageCommit) evidenceAfter(held Evidence, obs contract.Observation, change contract.Change) (Evidence, error) {
	next := held
	if change == contract.ChangeNew {
		id, err := newID(c.s.ids, domain.EvidenceID{}, domain.EvidenceIDFrom, "an evidence")
		if err != nil {
			return Evidence{}, err
		}
		next = Evidence{
			ID: id, Workspace: c.cmd.Workspace, Connection: c.cmd.Connection, Resource: c.cmd.Resource,
			Engine: c.cmd.Access.Engine, Origin: c.conn.Origin(), FirstSeenAt: c.now,
		}
	}
	next.ObservedAt, next.Generation = c.now, c.next.Generation
	if change == contract.ChangeNone || change == contract.ChangeStale {
		if change == contract.ChangeNone && confirmsEvidence(held, obs) {
			next.VerifiedAt = c.now
		}
		return next, nil
	}
	next.VerifiedAt = c.now
	if change.Material() {
		next.Revision++
		next.ChangedAt = c.now
	}
	if obs.Deleted {
		// A tombstone carries no content: the evidence keeps what it had,
		// with the version and time of the deletion.
		next.State, next.Version, next.UpdatedAt = EvidenceDeleted, obs.Version, obs.UpdatedAt
		return next, nil
	}
	next.State, next.Observation = EvidencePresent, obs
	// An object that came back is claimed by the resource that lists it
	// now, and content that retention removed is there again.
	if change == contract.ChangeRestored {
		next.Resource = c.cmd.Resource
	}
	next.ContentRemovedAt = time.Time{}
	return next, nil
}

func confirmsEvidence(held Evidence, obs contract.Observation) bool {
	return obs.Version == held.Version && obs.UpdatedAt.Equal(held.UpdatedAt) &&
		((held.State == EvidenceDeleted && obs.Deleted) ||
			(held.State == EvidencePresent && !obs.Deleted && obs.Fingerprint == held.Fingerprint))
}

// store saves the evidence and, for a material change, queues its work
// entry and lets the proposal of its object follow.
func (c *pageCommit) store(ctx context.Context, e Evidence, change contract.Change) error {
	if err := c.tx.SaveEvidence(ctx, e); err != nil {
		return err
	}
	if !change.Material() {
		return nil
	}
	if err := c.tx.RecordEvidenceRevision(ctx, e.Workspace, e.ID, e.MaterialRevision(change)); err != nil {
		return err
	}
	if change != contract.ChangeNew {
		ref := domain.EvidenceRef{Evidence: e.ID, Revision: e.Revision}
		if err := c.tx.AppendEvidenceContextChanges(ctx, e.Workspace, ref, e.ChangedAt); err != nil {
			return err
		}
	}
	if err := c.queue(ctx, e, change); err != nil {
		return err
	}
	decision, err := c.considerFlow(ctx, e)
	if err != nil {
		return err
	}
	return c.follow(ctx, e, decision)
}

// queue queues the durable work entry of a material change.
func (c *pageCommit) queue(ctx context.Context, e Evidence, change contract.Change) error {
	id, err := newID(c.s.ids, domain.EffectID{}, domain.EffectIDFrom, "an effect")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Evidence string `json:"evidence_id"`
		Revision int64  `json:"revision"`
		Change   string `json:"change"`
	}{e.ID.String(), int64(e.Revision), string(change)}, json.Deterministic(true))
	if err != nil {
		return errOfThisBuild("encode the work entry of evidence", e.ID.String(), err)
	}
	_, err = c.tx.EnqueueEffect(ctx, Effect{
		ID: id, Workspace: e.Workspace, Kind: EffectEvidenceChanged,
		DedupeKey: "evidence:" + e.ID.String() + ":" + e.Revision.String(), Payload: payload, CreatedAt: c.now,
	})
	return err
}

// follow creates the proposal of a new task for evidence that asks for
// something and has none, or lets the proposal there is follow its
// evidence.
func (c *pageCommit) follow(ctx context.Context, e Evidence, decision FlowOutcome) error {
	key := domain.NewTaskDedupeKey(e.Connection, e.ExternalID)
	p, found, err := c.tx.ProposalByKey(ctx, e.Workspace, key)
	if err != nil {
		return err
	}
	reason := e.supersededReason()
	if !found {
		if reason != "" || decision.skipsCapture() {
			return nil
		}
		return c.propose(ctx, e, key)
	}
	next, changed := p.Follow(e.Revision, reason, c.now)
	if !changed {
		return nil
	}
	if err := c.tx.UpdateProposal(ctx, next, p.Revision()); err != nil {
		return err
	}
	c.touched = append(c.touched, touchProposal(p, next))
	return nil
}

func (c *pageCommit) propose(ctx context.Context, e Evidence, key string) error {
	id, err := newID(c.s.ids, domain.ProposalID{}, domain.ProposalIDFrom, "a proposal")
	if err != nil {
		return err
	}
	p, err := domain.ProposeNewTask(domain.NewCaptureProposal{
		ID: id, WorkspaceID: e.Workspace, Evidence: e.ID, EvidenceRevision: e.Revision, DedupeKey: key, At: c.now,
	})
	if err != nil {
		// The proposal is built from evidence the commit just stored: a
		// refusal is a bug of this build, so the error carries no class.
		return errOfThisBuild("propose a task for evidence", e.ID.String(), err)
	}
	if err := c.tx.InsertProposal(ctx, p); err != nil {
		return err
	}
	c.touched = append(c.touched, touchProposal(domain.CaptureProposal{}, p))
	return nil
}

// touchProposal describes what a commit did to a proposal that was before
// and is after; before is the zero proposal for a new one.
func touchProposal(before, after domain.CaptureProposal) AuditEntry {
	entry := AuditEntry{Kind: KindProposal, ID: after.ID().String(), Before: before.Revision(), After: after.Revision()}
	if before.State() != after.State() {
		entry.Fields = []string{"state"}
	}
	return entry
}

// markMissing marks the evidence of the resource that a full scan with
// complete coverage did not list, when the page ended such a scan.
func (c *pageCommit) markMissing(ctx context.Context) error {
	if !c.next.ShowsAbsence(c.cmd.Manifest, c.cmd.Access.Capability) {
		return nil
	}
	unlisted, err := c.tx.UnlistedEvidence(ctx, c.cmd.Workspace, c.cmd.Connection, c.cmd.Resource, c.next.Generation,
		MaxMissingPerCommit+1)
	if err != nil {
		return err
	}
	if len(unlisted) > MaxMissingPerCommit {
		unlisted, c.truncated = unlisted[:MaxMissingPerCommit], true
	}
	for i := range unlisted {
		e := unlisted[i]
		e.State, e.ChangedAt = EvidenceMissing, c.now
		e.Revision++
		c.changes = append(c.changes, EvidenceChange{Evidence: e.ID, ExternalID: e.ExternalID, Change: contract.ChangeMissing})
		if err := c.store(ctx, e, contract.ChangeMissing); err != nil {
			return err
		}
	}
	return nil
}
