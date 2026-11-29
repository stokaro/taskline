package application

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ChangeOp says what a change record reports.
type ChangeOp string

// Change operations.
const (
	// ChangeChanged reports an entity the commit changed, at its new
	// revision.
	ChangeChanged ChangeOp = "changed"
	// ChangeDerived reports an entity whose fields derived at read time
	// changed, such as a task's effective organization after its group
	// changed. The revision is the one the entity has; nothing in the
	// entity itself changed (docs/data-model.md §2).
	ChangeDerived ChangeOp = "derived"
)

// ChangeRecord is one entry of a workspace's change feed: an entity whose
// revision a commit changed, or whose derived fields it changed, and its
// revision (docs/data-model.md §9). An entity the command touched without
// changing it is in the command's affected set ([Affected]) and not in the
// feed. A record names the entity and never carries its content, so a
// client reads the entity again through the ordinary, authorized queries.
type ChangeRecord struct {
	Workspace domain.WorkspaceID
	// Seq is the workspace's change sequence that the commit took.
	Seq int64
	// Ordinal orders the records of one commit, from 0.
	Ordinal  int
	Kind     string
	ID       string
	Revision domain.Revision
	Op       ChangeOp
	// CommittedAt is the time of the command.
	CommittedAt time.Time
}

// FeedPosition is a position in a workspace's change feed: every commit
// through Seq, and the first Index records of the commit Seq+1. Every
// commit after the feed's floor has a record, so that commit follows Seq.
type FeedPosition struct {
	Seq   int64
	Index int
}

// Feed is the position of a workspace's change feed.
type Feed struct {
	// Epoch names the history the sequences belong to. It changes when
	// the store is restored from a backup, which may hold an older history
	// whose sequences the store then takes again; a position from another
	// epoch says nothing about this one. A client treats it as opaque.
	Epoch string
	// Floor is the sequence up to which the feed has no records: commits
	// made before the store kept change records, or whose records were
	// pruned. Every commit after it has at least one record.
	Floor int64
	// Seq is the sequence of the last commit.
	Seq int64
}

// ClientKind says how a principal reached the core when it ran a command
// ([domain.ClientKind]); provenance records it too.
type ClientKind = domain.ClientKind

// Client kinds.
const (
	// ClientLocal is a local program acting for the principal directly,
	// such as the CLI or the app.
	ClientLocal = domain.ClientLocal
	// ClientMCP is a registered MCP client.
	ClientMCP = domain.ClientMCP
	// ClientSystem is the core acting on its own, at start or in a
	// scheduled job, never for a request: its records name the principal
	// the changed state belongs to, no client and no idempotency key, and
	// give the reason of the change.
	ClientSystem = domain.ClientSystem
	// ClientChannel is a notification channel acting for its owner
	// ([Service.ReceiveChannelUpdate]): its records name the channel by
	// ID and by name.
	ClientChannel = domain.ClientChannel
)

// AuditReason is the machine code of why a command did not apply as
// asked. It is never free text from the caller.
type AuditReason string

// Audit reasons.
const (
	// ReasonUnchanged: the state already was what the command asked for.
	ReasonUnchanged AuditReason = "unchanged"
	// ReasonMissingScope: the MCP client lacks a scope the command needs.
	ReasonMissingScope AuditReason = "missing_scope"
	// ReasonOwnerOnly: only the owner runs the command, never an MCP
	// client.
	ReasonOwnerOnly AuditReason = "owner_only"
	// ReasonTZRulesChanged: the core moved the overdue time of date
	// deadlines because the rules of their zones changed
	// ([Service.ReconcileDeadlines]).
	ReasonTZRulesChanged AuditReason = "tz_rules_changed"
	// ReasonRetentionExpired: the core purged deleted tasks whose
	// retention window had passed ([Service.PurgeDeleted]).
	ReasonRetentionExpired AuditReason = "retention_expired"
	// ReasonStaleAction: a notification action no longer applied, so the
	// command changed nothing ([OutcomeStaleAction]).
	ReasonStaleAction AuditReason = "stale_action"
	// ReasonReminderPassed: the core made done the reminders whose instant
	// passed while their task was not alertable
	// ([Service.ReconcileReminders]).
	ReasonReminderPassed AuditReason = "reminder_passed"
	// ReasonSourceCollected: the core stored a page of a source, and the
	// proposals that follow from it changed
	// ([Service.CommitSourcePage]).
	ReasonSourceCollected AuditReason = "source_collected"
)

// CheckAuditRecord checks the rules of r that the store's constraints
// state and that this build gives meaning to: a client kind it knows,
// and a reason it knows for the outcome and the kind. An applied record
// has a reason only when the core made the change on its own
// ([ClientSystem]); an unchanged one has [ReasonUnchanged], or
// [ReasonStaleAction] for a notification action that no longer applied; a
// denial has [ReasonMissingScope] or [ReasonOwnerOnly]. The storage adapter reads
// every stored record through it after an upgrade, so a build that no
// longer knows a kind or a reason refuses the upgrade instead of keeping
// records it cannot explain.
func CheckAuditRecord(r AuditRecord) error {
	switch r.ClientKind {
	case ClientLocal, ClientMCP, ClientSystem, ClientChannel:
	default:
		return errors.New("unknown client kind " + strconv.Quote(string(r.ClientKind)))
	}
	var ok bool
	switch r.Outcome {
	case OutcomeApplied:
		ok = r.Reason == "" && r.ClientKind != ClientSystem || systemReason(r.Reason) && r.ClientKind == ClientSystem
	case OutcomeUnchanged:
		ok = (r.Reason == ReasonUnchanged || r.Reason == ReasonStaleAction) && r.ClientKind != ClientSystem
	case OutcomeDenied:
		ok = (r.Reason == ReasonMissingScope || r.Reason == ReasonOwnerOnly) && r.ClientKind == ClientMCP
	case OutcomeAlreadyApplied, OutcomeStaleAction:
		// A replay writes no audit record, and a stale notification action
		// is recorded as unchanged with the reason stale_action.
		return errors.New("an audit record has no outcome " + string(r.Outcome))
	default:
		return errors.New("unknown outcome " + strconv.Quote(string(r.Outcome)))
	}
	if !ok {
		return errors.New("the reason " + strconv.Quote(string(r.Reason)) + " does not go with the outcome " + string(r.Outcome) +
			" and the client kind " + string(r.ClientKind))
	}
	return nil
}

// systemReason reports whether reason is one a change the core made on its
// own gives.
func systemReason(reason AuditReason) bool {
	return reason == ReasonTZRulesChanged || reason == ReasonRetentionExpired || reason == ReasonReminderPassed ||
		reason == ReasonSourceCollected
}

// AuditRecord is the accountability record of one accepted command, or of
// one policy denial of an MCP client (docs/security-and-policy.md §5): who
// ran which command through which client, its outcome and reason, the
// request and the build, and what it did to each entity. It holds field
// names and never field values or command arguments, so a title or a note
// does not leak into the audit trail, and it never holds a token or a
// token hash.
type AuditRecord struct {
	ID domain.AuditID
	// Workspace is the workspace of the command, or zero for a command
	// outside one, such as a change to an MCP client. A denial has the
	// workspace the MCP client is bound to, whatever the command.
	Workspace domain.WorkspaceID
	// CommitSeq is the workspace's change sequence after the command; it
	// is meaningful only with a workspace, and a denial, which commits
	// nothing, has none.
	CommitSeq   int64
	CommandType string
	Outcome     Outcome
	// Reason says why the command did not apply as asked: it is set for
	// [OutcomeUnchanged] and [OutcomeDenied] and empty for
	// [OutcomeApplied].
	Reason     AuditReason
	Actor      domain.PrincipalID
	ClientKind ClientKind
	// Client is the MCP client of a [ClientMCP] record. It, not the name,
	// identifies the client.
	Client domain.ClientID
	// ClientName is the MCP client's registered name, or the name a local
	// program gave for itself, which proves nothing; "" when a local
	// program gave none.
	ClientName string
	// Key is the command's idempotency key; zero for a command that
	// takes none.
	Key domain.IdempotencyKey
	// Affected is the command's affected set. A denial has at most the
	// target its command named, when that exists, without revisions or
	// fields: a task, a group or an organization by ID, or a client by
	// name.
	Affected []AuditEntry
	// RequestID is the transport request that ran the command; "" when
	// the caller gave none ([WithRequestID]).
	RequestID string
	// Version and BuildID identify the build that ran the command
	// ([Config]).
	Version string
	BuildID string
	// CreatedAt is the time of the command.
	CreatedAt time.Time
	// RepeatCount and LastSeenAt count the denials that the service and
	// the store coalesced into this record ([Tx.RepeatDenial],
	// [Tx.CountDenials]). Every other record has 1 and its creation time.
	RepeatCount int
	LastSeenAt  time.Time
}

// AuditEntry is what a command did to one entity: the revision before and
// after it and the names of the fields it changed. An entity the command
// left as it was has equal revisions and no fields; one it created has
// Before 0. An entity without revisions, such as an MCP client, has
// neither.
type AuditEntry struct {
	Kind   string
	ID     string
	Before domain.Revision
	After  domain.Revision
	Fields []string
}

// applied is what a command's apply step did: the entity it acted on as
// it left it, what it did to each entity it touched, and the entities
// whose derived fields changed. The commit step turns it into the result,
// the change records, the receipt and the audit record.
type applied struct {
	entity Entity
	// touched is the command's affected set: every entity it touched,
	// with its revision before and after, an unchanged one included. The
	// result, the receipt and the audit record list all of them; the
	// change feed lists only those whose revision changed.
	touched []AuditEntry
	// derived are the derived invalidations: entities at an unchanged
	// revision whose derived fields changed.
	derived []Affected
	// stale is set when a notification action no longer applied: the
	// state that made it stale. The command then changed nothing.
	stale string
	// source is the source origin that the task of an accepted proposal
	// was copied from ([provenanceAcceptance]).
	source domain.SourceOriginID
}

// touchTask describes what a command did to a task that was before and
// is after; before is the zero Task for a task the command created.
func touchTask(before, after domain.Task) AuditEntry {
	return AuditEntry{
		Kind: KindTask, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// commit writes the envelope of an accepted command in its transaction
// (docs/architecture.md §4): a change record for each entity the command
// changed and each derived invalidation, under the next change sequence;
// the provenance its rule names ([provenanceRules]); the receipt; and the
// audit record, all at the time now of the command. A command type
// without a provenance rule fails before anything is written. A
// command that changed nothing advances no sequence and records no
// change, but it is audited as unchanged. It returns the change records it
// wrote, which the command publishes once the transaction has committed.
func (s *Service) commit(
	ctx context.Context, tx Tx, key ReceiptKey, who auditActor, m mutation, a applied, now time.Time,
) (MutationResult, []ChangeRecord, error) {
	rule, err := provenanceRuleOf(m.command)
	if err != nil {
		return MutationResult{}, nil, err
	}
	changes := changesOf(m.workspace, a, now)
	res := MutationResult{Outcome: OutcomeUnchanged, CommandType: m.command, Entity: a.entity}
	for _, t := range a.touched[:min(len(a.touched), MaxAffected)] {
		res.Affected = append(res.Affected, Affected{Kind: t.Kind, ID: t.ID, Revision: t.After})
	}
	res.AffectedTruncated = len(a.touched) > MaxAffected
	if len(changes) == 0 {
		res.CommitSeq, err = tx.CommitSeq(ctx, m.workspace)
	} else {
		res.Outcome = OutcomeApplied
		res.CommitSeq, err = recordChanges(ctx, tx, m.workspace, changes)
	}
	if err != nil {
		return MutationResult{}, nil, err
	}
	err = s.recordProvenance(ctx, tx, who, rule, m.workspace, a, now)
	if err != nil {
		return MutationResult{}, nil, err
	}
	result, err := encodeResult(m.command, a.entity)
	if err == nil && a.stale != "" {
		result, err = staleResult(result, a.stale)
	}
	if err != nil {
		return MutationResult{}, nil, err
	}
	err = tx.SaveReceipt(ctx, Receipt{
		Key: key, RequestHash: m.hash, CommandType: m.command, WorkspaceID: m.workspace, Outcome: res.Outcome,
		CommitSeq: res.CommitSeq, Affected: res.Affected, AffectedTruncated: res.AffectedTruncated, Result: result, CreatedAt: now,
	})
	if err != nil {
		return MutationResult{}, nil, err
	}
	rec := who.record(m.command, res.Outcome, a.touched, now)
	rec.Workspace, rec.CommitSeq, rec.Key = m.workspace, res.CommitSeq, m.key
	if res.Outcome == OutcomeUnchanged {
		rec.Reason = ReasonUnchanged
	}
	if a.stale != "" {
		rec.Reason = ReasonStaleAction
		res.Outcome, res.Stale = OutcomeStaleAction, a.stale
	}
	if err := s.audit(ctx, tx, rec); err != nil {
		return MutationResult{}, nil, err
	}
	return res, changes, nil
}

// MaxAffected is the most entities a result names in its affected set.
// A command can touch more, such as deleting a group with many tasks:
// its result then names the first MaxAffected and reports the cap, so the
// result fits one frame of the local protocol with room to spare.
const MaxAffected = 5000

// changesOf returns the change records of a command, without their
// sequence: one per entity whose revision it changed, then one per derived
// invalidation.
func changesOf(ws domain.WorkspaceID, a applied, at time.Time) []ChangeRecord {
	var out []ChangeRecord
	for _, t := range a.touched {
		if t.After != t.Before {
			out = append(out, ChangeRecord{Workspace: ws, Kind: t.Kind, ID: t.ID, Revision: t.After, Op: ChangeChanged, CommittedAt: at})
		}
	}
	for _, d := range a.derived {
		out = append(out, ChangeRecord{Workspace: ws, Kind: d.Kind, ID: d.ID, Revision: d.Revision, Op: ChangeDerived, CommittedAt: at})
	}
	return out
}

// recordChanges advances the workspace's change sequence and stores the
// records under it, numbered in their order.
func recordChanges(ctx context.Context, tx Tx, ws domain.WorkspaceID, changes []ChangeRecord) (int64, error) {
	seq, err := tx.BumpCommitSeq(ctx, ws)
	if err != nil {
		return 0, err
	}
	for i := range changes {
		changes[i].Seq, changes[i].Ordinal = seq, i
	}
	return seq, tx.RecordChanges(ctx, changes)
}

// auditActor is who ran a command, as its audit record names them.
type auditActor struct {
	principal domain.PrincipalID
	kind      ClientKind
	client    domain.ClientID
	name      string
}

// auditActorOf names the actor of a command: through the MCP client c,
// which the command layer looked up, or directly through a local program.
func auditActorOf(actor Actor, c Client) auditActor {
	if ch := actor.channel; !ch.id.IsZero() {
		return auditActor{principal: actor.Principal, kind: ClientChannel, client: domain.ChannelClient(ch.id), name: ch.name}
	}
	if c.ID.IsZero() {
		return auditActor{principal: actor.Principal, kind: ClientLocal, name: actor.LocalClient}
	}
	return auditActor{principal: actor.Principal, kind: ClientMCP, client: c.ID, name: c.Name.String()}
}

// record returns the audit record of a command the actor ran, without its
// ID, workspace, sequence and idempotency key.
func (a auditActor) record(command string, outcome Outcome, touched []AuditEntry, at time.Time) AuditRecord {
	return AuditRecord{
		CommandType: command, Outcome: outcome, Actor: a.principal, ClientKind: a.kind, Client: a.client, ClientName: a.name,
		Affected: touched, CreatedAt: at,
	}
}

// audit completes rec and stores it.
func (s *Service) audit(ctx context.Context, tx Tx, rec AuditRecord) error {
	rec, err := s.completeAudit(ctx, rec)
	if err != nil {
		return err
	}
	return tx.InsertAudit(ctx, rec)
}

// completeAudit gives rec a new ID, the request ID of ctx and the build
// that runs the command.
func (s *Service) completeAudit(ctx context.Context, rec AuditRecord) (AuditRecord, error) {
	u, err := s.ids.NewUUID()
	if err != nil {
		return AuditRecord{}, errx.Wrap("generate an audit record ID", err)
	}
	if rec.ID, err = domain.AuditIDFrom(u); err != nil {
		return AuditRecord{}, errx.Wrap("generate an audit record ID", err)
	}
	rec.RequestID, rec.Version, rec.BuildID = RequestID(ctx), s.version, s.buildID
	return rec, nil
}
