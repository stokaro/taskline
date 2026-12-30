package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Command types of the proposal commands.
const (
	CommandAcceptProposal  = "proposals.accept"
	CommandDismissProposal = "proposals.dismiss"
)

// sourceRefPrefix starts the source reference of a source origin that
// collection made: it names the source connection.
const sourceRefPrefix = "source_connection:"

// sourceLinkLabel is the label of the link an accepted proposal gives its
// task to the source object.
const sourceLinkLabel = "Source"

// ProposalEntity is a capture proposal as a command left it.
type ProposalEntity struct {
	Proposal domain.CaptureProposal
}

func (e ProposalEntity) encode() ([]byte, error) { return encodeProposal(e.Proposal) }

func (e ProposalEntity) ref() Affected {
	return Affected{Kind: KindProposal, ID: e.Proposal.ID().String(), Revision: e.Proposal.Revision()}
}

// proposalDoc is the stored form of a proposal in a receipt result.
type proposalDoc struct {
	ID               string    `json:"id"`
	WorkspaceID      string    `json:"workspace_id"`
	Revision         int64     `json:"revision"`
	Kind             string    `json:"kind"`
	Evidence         string    `json:"evidence_id"`
	EvidenceRevision int64     `json:"evidence_revision"`
	State            string    `json:"state"`
	Superseded       string    `json:"superseded_reason,omitzero"`
	Task             string    `json:"task_id,omitzero"`
	DedupeKey        string    `json:"dedupe_key"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	DecidedAt        time.Time `json:"decided_at,omitzero"`
	DecidedBy        string    `json:"decided_by,omitzero"`
}

func encodeProposal(p domain.CaptureProposal) ([]byte, error) {
	r := p.Record()
	return encodeDoc(proposalDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), Kind: string(r.Kind),
		Evidence: r.Evidence.String(), EvidenceRevision: int64(r.EvidenceRevision), State: string(r.State),
		Superseded: string(r.Superseded), Task: r.Task.String(), DedupeKey: r.DedupeKey, CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt, DecidedAt: r.DecidedAt, DecidedBy: r.DecidedBy.String(),
	})
}

// decodeProposalEntity restores the proposal stored in a receipt result.
// Any failure means the stored result is corrupt.
func decodeProposalEntity(b []byte) (Entity, error) {
	var doc proposalDoc
	if err := json.Unmarshal(b, &doc, json.RejectUnknownMembers(true)); err != nil {
		return nil, errCorruptResult(err)
	}
	r := domain.CaptureProposalRecord{
		Revision: domain.Revision(doc.Revision), Kind: domain.ProposalKind(doc.Kind), EvidenceRevision: domain.Revision(doc.EvidenceRevision),
		State: domain.ProposalState(doc.State), Superseded: domain.SupersededReason(doc.Superseded), DedupeKey: doc.DedupeKey,
		CreatedAt: doc.CreatedAt, UpdatedAt: doc.UpdatedAt, DecidedAt: doc.DecidedAt,
	}
	var errs []error
	var err error
	r.ID, err = domain.ParseProposalID(doc.ID)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(doc.WorkspaceID)
	errs = append(errs, err)
	r.Evidence, err = domain.ParseEvidenceID(doc.Evidence)
	errs = append(errs, err)
	r.Task, err = optionalID(doc.Task, domain.ParseTaskID)
	errs = append(errs, err)
	r.DecidedBy, err = optionalID(doc.DecidedBy, domain.ParsePrincipalID)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return nil, errCorruptResult(joined)
	}
	p, err := domain.RestoreCaptureProposal(r)
	if err != nil {
		return nil, errCorruptResult(err)
	}
	return ProposalEntity{Proposal: p}, nil
}

// AcceptProposal asks to accept a pending proposal of a new task at the
// revision the caller last saw.
type AcceptProposal struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ProposalID
	ExpectedRevision domain.Revision
	// Task is the client-generated ID of the task; when it is zero the
	// service generates one, and the receipt keeps it.
	Task domain.TaskID
	// Group is the group the task goes to; the zero ID is Inbox.
	Group domain.GroupID
}

// AcceptProposal accepts a pending proposal: it creates the task the
// proposal proposes through the same path as any other creation
// ([Service.CreateTask]), with the title and the text of the evidence as
// it is now, and marks the proposal accepted with that task. Only now
// does a collected object become a task.
//
// The task belongs to the organization of the source connection, as an
// explicit assignment that needs no approval, whoever accepts: the owner,
// the command line or an MCP client. A task from a personal source
// inherits the organization of its group. The task's creation is recorded
// as copied from a source origin that names the connection, the object
// and its version, with the evidence's unchangeable origin, so key
// routing sees collected content and not typed text; the task also gets a
// link to the source object when the object has a URL.
//
// A proposal whose source changed since the caller saw it has another
// revision and is refused with [ErrRevisionConflict], so nobody accepts
// text they did not see. A proposal that is not pending is refused. The
// result carries the task; a request repeated with the same idempotency
// key returns it again.
func (s *Service) AcceptProposal(ctx context.Context, actor Actor, cmd AcceptProposal) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "proposal", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAcceptProposal, cmd.Workspace, struct {
		ID       string `json:"id"`
		Expected int64  `json:"expected_revision"`
		Task     string `json:"task_id,omitzero"`
		Group    string `json:"group_id,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Task.String(), cmd.Group.String()})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandAcceptProposal, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.acceptProposal(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) acceptProposal(ctx context.Context, tx Tx, actor Actor, cmd AcceptProposal, now time.Time) (applied, error) {
	p, err := proposalAt(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
	if err != nil {
		return applied{}, err
	}
	if p.State() != domain.ProposalPending {
		_, refused := p.Accept(domain.TaskID{}, now, actor.Principal)
		return applied{}, refused
	}
	candidate, err := candidateForTarget(ctx, tx, p, domain.TaskID{})
	if err != nil {
		return applied{}, err
	}
	e, err := tx.Evidence(ctx, cmd.Workspace, p.Evidence())
	if err != nil {
		return applied{}, err
	}
	conn, err := tx.SourceConnection(ctx, cmd.Workspace, e.Connection)
	if err != nil {
		return applied{}, err
	}
	org := domain.Inherited()
	if !conn.Organization().IsZero() {
		org = domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: conn.Organization()}
	}
	a, err := s.createTask(ctx, tx, actor, CreateTask{
		Workspace: cmd.Workspace, ID: cmd.Task, Title: e.Title, Details: e.Body, Group: cmd.Group, Organization: org,
	}, now)
	if err != nil {
		return applied{}, err
	}
	task, _, err := touchedTask(a)
	if err != nil {
		return applied{}, err
	}
	origin, err := s.originOf(ctx, tx, e)
	if err != nil {
		return applied{}, err
	}
	if lerr := s.linkSource(ctx, tx, actor, task, e, origin, now); lerr != nil {
		return applied{}, lerr
	}
	accepted, err := p.Accept(task.ID(), now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if uerr := tx.UpdateProposal(ctx, accepted, p.Revision()); uerr != nil {
		return applied{}, uerr
	}
	if bindErr := bindCandidate(ctx, tx, cmd.Workspace, candidate, task.ID()); bindErr != nil {
		return applied{}, bindErr
	}
	a.touched = append(a.touched, touchProposal(p, accepted))
	a.source = origin
	return a, nil
}

// proposalAt returns the proposal when it is at the expected revision,
// and a revision conflict that carries it otherwise.
func proposalAt(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.ProposalID, expected domain.Revision,
) (domain.CaptureProposal, error) {
	p, err := tx.Proposal(ctx, ws, id)
	if err != nil {
		return domain.CaptureProposal{}, err
	}
	if p.Revision() != expected {
		return domain.CaptureProposal{}, revisionConflict(expected, ProposalEntity{Proposal: p})
	}
	return p, nil
}

// originOf stores the source origin of the evidence in its current
// version and returns its ID: which connection, which object and version,
// when it was last seen, and whose it is.
func (s *Service) originOf(ctx context.Context, tx Tx, e Evidence) (domain.SourceOriginID, error) {
	id, err := newID(s.ids, domain.SourceOriginID{}, domain.SourceOriginIDFrom, "a source origin")
	if err != nil {
		return domain.SourceOriginID{}, err
	}
	o, err := domain.NewSourceOrigin(domain.SourceOriginRecord{
		ID: id, WorkspaceID: e.Workspace, Kind: sourceKind(e.Engine), SourceRef: sourceRefPrefix + e.Connection.String(),
		ExternalObjectID: e.ExternalID, ExternalVersion: e.Version, URL: e.URL, CapturedAt: e.ObservedAt, Origin: e.Origin,
	})
	if err != nil {
		// The evidence passed the connector contract's checks: a refusal
		// is a bug of this build, so the error carries no class.
		return domain.SourceOriginID{}, errOfThisBuild("record the source origin of evidence", e.ID.String(), err)
	}
	return id, tx.InsertSourceOrigin(ctx, o)
}

// linkSource gives the task a link to the source object when it has a
// URL: a source reference that names the origin.
func (s *Service) linkSource(
	ctx context.Context, tx Tx, actor Actor, task domain.Task, e Evidence, origin domain.SourceOriginID, now time.Time,
) error {
	if e.URL == "" {
		return nil
	}
	author, err := authorOf(ctx, tx, actor)
	if err != nil {
		return err
	}
	id, err := newID(s.ids, domain.TaskLinkID{}, domain.TaskLinkIDFrom, "a link")
	if err != nil {
		return err
	}
	key, err := place(nil, []domain.TaskLink(nil), domain.TaskLink.SortKey, func(domain.TaskLink, domain.SortKey) error { return nil })
	if err != nil {
		return err
	}
	l, err := domain.CreateTaskLink(domain.NewTaskLink{
		ID: id, WorkspaceID: task.WorkspaceID(), TaskID: task.ID(), Kind: domain.LinkSourceReference, Target: e.URL,
		Label: sourceLinkLabel, SourceOrigin: origin, SortKey: key, Author: author, At: now,
	})
	if err != nil {
		return errOfThisBuild("link to its source task", task.ID().String(), err)
	}
	return tx.InsertTaskLink(ctx, l)
}

// DismissProposal asks to dismiss a pending proposal at the revision the
// caller last saw.
type DismissProposal struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ProposalID
	ExpectedRevision domain.Revision
}

// DismissProposal dismisses a pending proposal. The decision is durable:
// the source object is not proposed again however often its source is
// scanned or its text changes. A proposal at another revision is refused
// with [ErrRevisionConflict], and one that is not pending is refused.
func (s *Service) DismissProposal(ctx context.Context, actor Actor, cmd DismissProposal) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "proposal", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandDismissProposal, cmd.Workspace, struct {
		ID       string `json:"id"`
		Expected int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandDismissProposal, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			p, err := proposalAt(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision)
			if err != nil {
				return applied{}, err
			}
			dismissed, err := p.Dismiss(now, actor.Principal)
			if err != nil {
				return applied{}, err
			}
			if err := tx.UpdateProposal(ctx, dismissed, p.Revision()); err != nil {
				return applied{}, err
			}
			return applied{entity: ProposalEntity{Proposal: dismissed}, touched: []AuditEntry{touchProposal(p, dismissed)}}, nil
		},
	})
}

// ProposalFilter selects the proposals of a list.
type ProposalFilter struct {
	RelatedTo domain.ProposalID
	Attention string
	Principal domain.PrincipalID
	At        time.Time
	Task      domain.TaskID
	// States are the states to list; none lists every state.
	States []domain.ProposalState
	// Before continues a list after the proposal created at the time with
	// the ID; the zero time starts it.
	BeforeAt time.Time
	BeforeID domain.ProposalID
}

// ListProposals asks for one page of proposals.
type ListProposals struct {
	RelatedTo domain.ProposalID
	Attention string
	Workspace domain.WorkspaceID
	// States are the states to list; none lists the pending ones.
	States []domain.ProposalState
	// After is the last proposal of the page before; zero starts the list.
	After domain.ProposalID
	Limit int
}

// ProposalView is a proposal with the evidence it rests on and the source
// it comes from, as a list shows it.
type ProposalView struct {
	RelatedCount int
	Proposal     domain.CaptureProposal
	Evidence     Evidence
	// Provider and Account name the source connection, and Organization
	// the organization whose source it is, or zero for a personal one: the
	// organization the accepted task gets.
	Provider     string
	Account      string
	Organization domain.OrganizationID
	// MatchingTask is the visible task identified by an unambiguous source
	// link, for review. Its displayed revision is required for attachment.
	MatchingTask domain.Task
	// ReviewGroup is the grouping chosen by a verified rule for this evidence revision.
	ReviewGroup string
	// Candidate is the reviewed association. CandidateTask describes the
	// current target when it is still available for attachment.
	Candidate     ProposalCandidate
	CandidateTask domain.Task
}

// ProposalPage is one page of proposals, the latest created first.
type ProposalPage struct {
	Proposals []ProposalView
	// More reports that proposals exist after the last one returned.
	More bool
}

// ListProposals returns one page of the workspace's proposals in the
// given states, the pending ones by default, the latest created first,
// each with its evidence and its source. The actor needs the read scope.
// A page continues after the last proposal of the page before; a proposal
// decided or superseded in between has left the pending list and the
// list goes on after where it was.
func (s *Service) ListProposals(ctx context.Context, actor Actor, q ListProposals) (ProposalPage, error) {
	if q.Workspace.IsZero() {
		return ProposalPage{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	limit, err := pageLimit(q.Limit)
	if err != nil {
		return ProposalPage{}, err
	}
	states, err := listedStates(q.States)
	if err != nil {
		return ProposalPage{}, err
	}
	if !q.RelatedTo.IsZero() && q.Attention == "" {
		return ProposalPage{}, domain.Invalid("related_to", domain.ReasonInvalidValue, "choose review or held")
	}
	if q.Attention != "" {
		if q.Attention != "review" && q.Attention != "held" {
			return ProposalPage{}, domain.Invalid("attention", domain.ReasonInvalidValue, "choose review or held")
		}
		if !slices.Equal(states, []domain.ProposalState{domain.ProposalPending}) {
			return ProposalPage{}, domain.Invalid("states", domain.ReasonInvalidValue, "only pending proposals have an attention queue")
		}
	}
	var out ProposalPage
	err = s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		var page error
		filter := ProposalFilter{
			States: states, RelatedTo: q.RelatedTo,
			Attention: q.Attention, Principal: actor.Principal, At: s.now(),
		}
		out, page = proposalPage(ctx, tx, q, filter, limit)
		return page
	})
	if err != nil {
		return ProposalPage{}, err
	}
	return out, nil
}

// listedStates returns the states a list asks for: the pending state when
// it names none. An unknown state or one named twice is refused.
func listedStates(states []domain.ProposalState) ([]domain.ProposalState, error) {
	if len(states) == 0 {
		return []domain.ProposalState{domain.ProposalPending}, nil
	}
	for i, st := range states {
		if !slices.Contains(domain.ProposalStates(), st) || slices.Contains(states[:i], st) {
			return nil, domain.Invalid("states["+strconv.Itoa(i)+"]", domain.ReasonInvalidValue,
				"the state "+strconv.Quote(string(st))+" is unknown or listed twice")
		}
	}
	return states, nil
}

// proposalPage reads one page of proposals that match the filter, after
// the proposal the query names.
func proposalPage(ctx context.Context, tx ReadTx, q ListProposals, filter ProposalFilter, limit int) (ProposalPage, error) {
	if !q.After.IsZero() {
		after, err := tx.Proposal(ctx, q.Workspace, q.After)
		if err != nil {
			return ProposalPage{}, err
		}
		filter.BeforeAt, filter.BeforeID = after.Record().CreatedAt, after.ID()
	}
	if filter.Attention != "" {
		return reviewPage(ctx, tx, q.Workspace, filter, limit)
	}
	found, err := tx.Proposals(ctx, q.Workspace, filter, limit+1)
	if err != nil {
		return ProposalPage{}, err
	}
	var out ProposalPage
	if len(found) > limit {
		found, out.More = found[:limit], true
	}
	views := newProposalViews(tx, q.Workspace)
	for i := range found {
		v, err := views.view(ctx, found[i])
		if err != nil {
			return ProposalPage{}, err
		}
		out.Proposals = append(out.Proposals, v)
	}
	return out, nil
}

// proposalViews builds the views of a page, reading each source
// connection once.
type proposalViews struct {
	tx    ReadTx
	ws    domain.WorkspaceID
	conns map[domain.SourceConnectionID]domain.SourceConnection
}

func newProposalViews(tx ReadTx, ws domain.WorkspaceID) *proposalViews {
	return &proposalViews{tx: tx, ws: ws, conns: map[domain.SourceConnectionID]domain.SourceConnection{}}
}

func (v *proposalViews) view(ctx context.Context, p domain.CaptureProposal) (ProposalView, error) {
	e, err := v.tx.Evidence(ctx, v.ws, p.Evidence())
	if err != nil {
		return ProposalView{}, err
	}
	conn, ok := v.conns[e.Connection]
	if !ok {
		if conn, err = v.tx.SourceConnection(ctx, v.ws, e.Connection); err != nil {
			return ProposalView{}, err
		}
		v.conns[e.Connection] = conn
	}
	r := conn.Record()
	view := ProposalView{Proposal: p, Evidence: e, Provider: r.Provider, Account: r.Account, Organization: r.Organization}
	if p.State() != domain.ProposalPending || e.State != EvidencePresent {
		return view, nil
	}
	view.Candidate, err = v.tx.ProposalCandidate(ctx, v.ws, p.ID())
	if err != nil {
		return ProposalView{}, err
	}
	if !view.Candidate.Task.IsZero() {
		view.CandidateTask, err = viewCandidateTask(ctx, v.tx, v.ws, view.Candidate.Task)
	} else {
		view.MatchingTask, err = matchProposalSource(ctx, v.tx, e)
	}
	if err != nil {
		return ProposalView{}, err
	}
	view.ReviewGroup, err = v.tx.FlowReviewGroup(ctx, v.ws, e.ID, e.Revision)
	return view, err
}

func viewCandidateTask(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (domain.Task, error) {
	task, err := tx.Task(ctx, ws, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Task{}, nil
	}
	if err != nil {
		return domain.Task{}, err
	}
	r := task.Record()
	if !r.DeletedAt.IsZero() || !r.ArchivedAt.IsZero() {
		return domain.Task{}, nil
	}
	return task, nil
}

// ReviewEntry is the most urgent proposal of one attention group, or
// one of its members when the caller drills into that group.
type ReviewEntry struct {
	ID    domain.ProposalID
	Count int
}

func reviewPage(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, f ProposalFilter, limit int) (ProposalPage, error) {
	found, err := tx.AttentionProposals(ctx, ws, f, limit+1)
	if err != nil {
		return ProposalPage{}, err
	}
	out := ProposalPage{More: len(found) > limit}
	views := newProposalViews(tx, ws)
	for i := range min(len(found), limit) {
		item, readErr := tx.Proposal(ctx, ws, found[i].ID)
		if readErr != nil {
			return ProposalPage{}, readErr
		}
		v, readErr := views.view(ctx, item)
		if readErr != nil {
			return ProposalPage{}, readErr
		}
		v.RelatedCount = found[i].Count
		out.Proposals = append(out.Proposals, v)
	}
	return out, nil
}
