// Package application is the one mutation path of Taskline
// (docs/architecture.md §4). Every adapter calls these commands and queries;
// they check the actor's membership, the command receipt and the expected
// revision, and commit the change together with its receipt in one
// transaction. The package depends on ports declared here, never on a storage
// engine or a transport.
package application

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"sync"
	"time"
	"uuid"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Store opens transactions. Update transactions must be serializable: the
// receipt check and the write it guards rely on no other writer running in
// between.
type Store interface {
	// Update runs fn in a read-write transaction. The transaction commits
	// durably when fn returns nil and rolls back otherwise; the error of fn
	// is returned unchanged.
	Update(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
	// View runs fn in a read-only transaction that sees one consistent
	// snapshot.
	View(ctx context.Context, fn func(ctx context.Context, tx ReadTx) error) error
}

// ReadTx reads within a transaction.
type ReadTx interface {
	AssistancePolicy(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) (AssistancePolicy, error)
	Guide(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID, fingerprint [32]byte) (GuideChoice, error)
	Attention(ctx context.Context, q AttentionQuery) (*AttentionRule, error)
	SourceProcessing(ctx context.Context, scope FlowScope) (ProcessingProgress, error)
	PendingEvidenceStage(ctx context.Context, ws domain.WorkspaceID, target domain.EvidenceRef) (string, error)
	DueEvidence(ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int) ([]string, error)
	EvidenceWork(ctx context.Context, ws domain.WorkspaceID, id string, now time.Time) (EvidenceWork, bool, error)
	RecheckTargets(ctx context.Context, scope FlowScope, limit int) ([]domain.EvidenceRef, error)
	// IsMember reports whether principal is an active member of workspace.
	IsMember(ctx context.Context, ws domain.WorkspaceID, principal domain.PrincipalID) (bool, error)
	// Workspaces lists the workspaces principal is a member of.
	Workspaces(ctx context.Context, principal domain.PrincipalID) ([]domain.WorkspaceID, error)
	// Task returns the task or an error classified [ErrNotFound].
	Task(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) (domain.Task, error)
	// Tasks returns up to limit tasks of ws that match the filter and sort
	// after the cursor, in the order of the filter: creation time, then
	// ID, or the sort key, then ID.
	Tasks(ctx context.Context, ws domain.WorkspaceID, filter TaskFilter, after Cursor, limit int) ([]domain.Task, error)
	// SearchTasks returns up to limit tasks of ws that the filter selects,
	// best match first, ties in creation order and then by ID.
	SearchTasks(ctx context.Context, ws domain.WorkspaceID, filter SearchFilter, limit int) ([]SearchMatch, error)
	// DateDeadlineTasks returns up to limit tasks of ws with a date
	// deadline whose ID sorts after the given one (from the first when it
	// is zero), in ID order, deleted and archived ones included. The store
	// reads them through an index of those tasks alone.
	DateDeadlineTasks(ctx context.Context, ws domain.WorkspaceID, after domain.TaskID, limit int) ([]domain.Task, error)
	// Receipt returns the receipt stored under key, and whether one exists.
	Receipt(ctx context.Context, key ReceiptKey) (Receipt, bool, error)
	// CommitSeq returns the workspace's current change sequence.
	CommitSeq(ctx context.Context, ws domain.WorkspaceID) (int64, error)
	// ChangeFeed returns the epoch, the floor and the current sequence of
	// the workspace's change feed.
	ChangeFeed(ctx context.Context, ws domain.WorkspaceID) (Feed, error)
	// Changes returns the change records of ws after the position after,
	// through the commit through, in sequence order and, within a commit,
	// in the order it recorded them: those of the commits in the range
	// (after.Seq, through] but the first after.Index records of the commit
	// after.Seq+1. It returns at most limit of them, the first ones.
	Changes(ctx context.Context, ws domain.WorkspaceID, after FeedPosition, through int64, limit int) ([]ChangeRecord, error)
	// Client returns the MCP client with the ID, active or revoked, or an
	// error classified [ErrNotFound].
	Client(ctx context.Context, id domain.ClientID) (Client, error)
	// ActiveClient returns the active MCP client with the name, and
	// whether there is one.
	ActiveClient(ctx context.Context, name domain.ClientName) (Client, bool, error)
	// HasClient reports whether principal has registered an MCP client
	// with the name, active or revoked.
	HasClient(ctx context.Context, principal domain.PrincipalID, name domain.ClientName) (bool, error)
	// Clients lists the active MCP clients of principal by name.
	Clients(ctx context.Context, principal domain.PrincipalID) ([]Client, error)
	// Organization returns the organization or an error classified
	// [ErrNotFound].
	Organization(ctx context.Context, ws domain.WorkspaceID, id domain.OrganizationID) (domain.Organization, error)
	// Organizations returns the organizations of ws, in any order.
	Organizations(ctx context.Context, ws domain.WorkspaceID) ([]domain.Organization, error)
	// Group returns the group, a deleted one included, or an error
	// classified [ErrNotFound].
	Group(ctx context.Context, ws domain.WorkspaceID, id domain.GroupID) (domain.Group, error)
	// Groups returns the groups of ws that are not deleted, in any order.
	Groups(ctx context.Context, ws domain.WorkspaceID) ([]domain.Group, error)
	// Subgroups returns the subgroups of parent, deleted ones included, in
	// any order.
	Subgroups(ctx context.Context, ws domain.WorkspaceID, parent domain.GroupID) ([]domain.Group, error)
	// PlacedTasks returns up to limit tasks of a group, or of Inbox for
	// the zero group, in manual order (the sort key, then the ID) after
	// the position, or from the start for the zero position. Archived
	// and deleted tasks are included: they keep their places.
	PlacedTasks(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID, after OrderPosition, limit int) ([]domain.Task, error)
	// LastPlacedTask returns the last task in the manual order of a group,
	// or of Inbox, and false when it holds none.
	LastPlacedTask(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) (domain.Task, bool, error)
	// InheritingTasks returns a reference at its revision to each task of
	// the group whose organization is inherited, every visibility
	// included, in ID order.
	InheritingTasks(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) ([]Affected, error)
	// ProvenanceEdges returns the provenance edges of the task in the
	// order they were written.
	ProvenanceEdges(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ProvenanceEdge, error)
	// FieldOverrides returns the field overrides of the task by field.
	FieldOverrides(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.FieldOverride, error)
	// EvidenceOrigins returns the source origins that the task's
	// provenance edges and links name, each once, by ID.
	EvidenceOrigins(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.SourceOrigin, error)
	// PurgeableTasks returns up to limit deleted tasks of ws that were
	// deleted at or before the given time, the earliest deletion first,
	// then by ID.
	PurgeableTasks(ctx context.Context, ws domain.WorkspaceID, deletedBy time.Time, limit int) ([]domain.Task, error)
	// CurrentContext returns the principal's current context in ws, and
	// false when the principal never resumed anything there.
	CurrentContext(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (domain.CurrentContext, bool, error)
	// ContextsOn returns the current contexts in ws that point at the
	// target, in any order.
	ContextsOn(ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget) ([]domain.CurrentContext, error)
	// Activity returns up to limit of the latest commands in ws that were
	// applied for a local program or an MCP client, not by the system, and
	// whose own entity, the first of their affected set, is the target: the
	// task, or for a group the group, one of its subgroups or a task placed
	// in either. The latest comes first: by time, then by commit sequence,
	// then by audit ID, each descending.
	Activity(ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget, limit int) ([]Activity, error)
	// RecentContexts returns up to limit of the targets that the principal
	// made its current context in ws with an applied context.resume, each
	// once with the time of its latest such resume, the latest first by
	// commit sequence. A target the workspace no longer has, or has
	// deleted, is left out.
	RecentContexts(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID, limit int) ([]ResumedTarget, error)
	// SourceOrigin returns a source origin of the workspace, or
	// [ErrNotFound].
	SourceOrigin(ctx context.Context, ws domain.WorkspaceID, id domain.SourceOriginID) (domain.SourceOrigin, error)
	// Contact returns a contact of the workspace with its methods in
	// their order, or [ErrNotFound].
	Contact(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID) (domain.Contact, error)
	// Contacts returns every contact of the workspace, in no order.
	Contacts(ctx context.Context, ws domain.WorkspaceID) ([]domain.Contact, error)
	// ContactTaskCount returns how many tasks of the workspace relate the
	// contact, deleted tasks included.
	ContactTaskCount(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID) (int, error)
	// TaskContacts returns the contacts of the task by sort key, then ID.
	TaskContacts(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskContact, error)
	// TaskLinks returns the links of the task by sort key, then ID.
	TaskLinks(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskLink, error)
	// TasksBySourceLink returns up to two distinct visible task IDs with the
	// exact source link and origin. A second ID makes the link ambiguous.
	TasksBySourceLink(ctx context.Context, ws domain.WorkspaceID, target string, origin domain.Origin) ([]domain.TaskID, error)

	// The source access and credential records that key and acquisition
	// routing read (internal/keyrouting).

	// CredentialEligibilities returns the credential eligibilities of ws
	// by ID, each with its models and endpoints.
	CredentialEligibilities(ctx context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error)
	// ManagedCredential returns the control and the health of a managed
	// credential, a deleted one included, or an error classified
	// [ErrNotFound].
	ManagedCredential(ctx context.Context, ws domain.WorkspaceID, id domain.CredentialID) (ManagedCredential, error)
	// ManagedCredentials returns the managed credentials of ws, deleted
	// ones included, by ID.
	ManagedCredentials(ctx context.Context, ws domain.WorkspaceID) ([]ManagedCredential, error)
	// CredentialSecretRefs returns the secret references that the
	// credentials of every workspace name, sorted.
	CredentialSecretRefs(ctx context.Context) ([]string, error)
	// InferenceRun returns the run or an error classified [ErrNotFound].
	InferenceRun(ctx context.Context, ws domain.WorkspaceID, id domain.RunID) (domain.InferenceRun, error)
	// Reservation returns the reservation or an error classified
	// [ErrNotFound].
	Reservation(ctx context.Context, ws domain.WorkspaceID, id domain.ReservationID) (domain.Reservation, error)
	// OpenReservations returns the open reservations of every workspace,
	// oldest first.
	OpenReservations(ctx context.Context) ([]domain.Reservation, error)
	// CachedAnalysis returns the decision saved for the current store generation.
	CachedAnalysis(ctx context.Context, ws domain.WorkspaceID, key AnalysisCacheKey) (CachedAnalysis, bool, error)
	// SourceAccessProfiles returns the source access profiles of ws by
	// ID, each with its capabilities.
	SourceAccessProfiles(ctx context.Context, ws domain.WorkspaceID) ([]domain.SourceAccessProfile, error)
	// SourceConnection returns the source connection, with its selected
	// resources, or an error classified [ErrNotFound].
	SourceConnection(ctx context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID) (domain.SourceConnection, error)
	// The records of source collection (docs/connectors-and-agents.md §2).

	// SourceConnections returns the source connections of ws by ID, each
	// with its selected resources.
	SourceConnections(ctx context.Context, ws domain.WorkspaceID) ([]domain.SourceConnection, error)
	// SourceProgress returns the position of the collection of the
	// connection's resource, and the zero Progress when it was never
	// collected.
	SourceProgress(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string) (contract.Progress, error)
	// Evidence returns the evidence with the ID, or an error classified
	// [ErrNotFound].
	Evidence(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID) (Evidence, error)
	// EvidenceRevisions returns up to limit snapshots, newest first. A nonzero
	// before excludes itself and newer revisions.
	EvidenceRevisions(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID, before domain.Revision,
		limit int) ([]EvidenceRevision, error)
	// EvidenceRevision reads the exact snapshot cited by a context item.
	EvidenceRevision(ctx context.Context, ws domain.WorkspaceID, ref domain.EvidenceRef) (EvidenceRevision, error)
	// RetainedFields lists fields retained by active decisions on the exact pair of revisions.
	RetainedFields(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, revision domain.Revision,
		ref domain.EvidenceRef) ([]string, error)
	// ContextItem reads an immutable revision, or the current head when zero.
	ContextItem(ctx context.Context, ws domain.WorkspaceID, id domain.ContextItemID, rev domain.Revision) (domain.ContextItem, error)
	// ContextItemIDs lists heads of an exact target after the given ID. A nonzero snapshotAt limits the list to applicable statements.
	ContextItemIDs(ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget, after domain.ContextItemID,
		limit int, snapshotAt time.Time) ([]domain.ContextItemID, error)
	// UnseenContextChanges reads one bounded page in its original sequence.
	UnseenContextChanges(ctx context.Context, q ContextChangeQuery) ([]ContextChange, error)
	// ContextItemDependents finds only heads that cite the evidence, newest
	// versions of each item only, with a bounded continuation.
	ContextItemDependents(ctx context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, after domain.ContextItemID,
		limit int) ([]domain.ContextItemID, error)
	// EvidenceOf returns the evidence the connection holds of the source
	// object with the external ID, and whether it holds any. The store
	// finds it through the index of that identity.
	EvidenceOf(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID string) (Evidence, bool, error)
	// EvidenceVersionSeen reports whether the version of the source
	// object is on record for the connection, whether or not evidence of
	// the object is held ([contract.Known]).
	EvidenceVersionSeen(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string) (bool, error)
	// UnlistedEvidence returns up to limit pieces of evidence of the
	// connection's resource that are present and that the scan with the
	// generation did not list, by ID.
	UnlistedEvidence(
		ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, generation int64, limit int,
	) ([]Evidence, error)
	// ExpiredEvidence returns up to limit pieces of evidence of the
	// workspace whose content is still cached, that last changed before
	// the time and that no pending proposal rests on, by ID.
	ExpiredEvidence(ctx context.Context, ws domain.WorkspaceID, before time.Time, limit int) ([]Evidence, error)
	// Proposal returns the capture proposal, or an error classified
	// [ErrNotFound].
	Proposal(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalID) (domain.CaptureProposal, error)
	// TaskIdentity reads aliases and the canonical ID of a former task.
	TaskIdentity(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) (TaskIdentity, error)
	// ProposalCandidate returns the latest reviewed association, if any.
	ProposalCandidate(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalID) (ProposalCandidate, error)
	// ProposalByKey returns the proposal of ws with the deduplication
	// key, and whether there is one.
	ProposalByKey(ctx context.Context, ws domain.WorkspaceID, key string) (domain.CaptureProposal, bool, error)
	// Proposals returns up to limit proposals of ws that the filter
	// selects, the latest created first and then by ID, descending.
	AttentionProposals(ctx context.Context, ws domain.WorkspaceID, filter ProposalFilter, limit int) ([]ReviewEntry, error)
	Proposals(ctx context.Context, ws domain.WorkspaceID, filter ProposalFilter, limit int) ([]domain.CaptureProposal, error)
	// ReviewMetrics counts review decisions and model budget charges.
	ReviewMetrics(ctx context.Context, ws domain.WorkspaceID, principal domain.PrincipalID) (ReviewMetrics, error)
	// SourceSchedule returns the schedule of the connection's resource,
	// and whether it has one.
	SourceSchedule(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string) (SourceSchedule, bool, error)
	// SourceSchedules returns the schedules of ws by connection and
	// resource.
	SourceSchedules(ctx context.Context, ws domain.WorkspaceID) ([]SourceSchedule, error)
	// DueSourceSchedules returns up to limit enabled schedules of ws that
	// are eligible at or before now, the earliest eligible first, then by
	// connection and resource. The store reads them through an index.
	DueSourceSchedules(ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int) ([]SourceSchedule, error)
	// SourceTaskPriority reports the strongest current reason a linked
	// active task needs a shorter interval for this exact source scope.
	SourceTaskPriority(
		ctx context.Context, ws domain.WorkspaceID, connection domain.SourceConnectionID, resource string,
		now time.Time, horizon time.Duration,
	) (CadenceReason, error)
	// SourceRun returns the run, or an error classified [ErrNotFound].
	SourceRun(ctx context.Context, ws domain.WorkspaceID, id domain.SourceRunID) (SourceRun, error)
	// SourceRuns returns up to limit runs of the connection's resource,
	// the latest started first, then by ID, descending.
	SourceRuns(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, limit int) ([]SourceRun, error)
	// FlowHead and FlowVersion read a workspace's version selection and
	// immutable rule. Missing records are classified [ErrNotFound].
	FlowHead(ctx context.Context, ws domain.WorkspaceID, id string) (FlowHead, error)
	FlowVersion(ctx context.Context, ws domain.WorkspaceID, id string, version int64) (FlowVersion, error)
	// ActiveFlowForScope returns the selected version of a source scope,
	// or reports that the scope uses ordinary collection.
	ActiveFlowForScope(ctx context.Context, scope FlowScope) (FlowVersion, bool, error)
	// FlowEvaluations returns recent evaluations of the flow, newest first.
	FlowEvaluations(ctx context.Context, ws domain.WorkspaceID, id string, limit int) ([]FlowEvaluation, error)
	// FlowReviewGroup returns the rule's review group at the observed evidence revision.
	FlowReviewGroup(ctx context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, revision domain.Revision) (string, error)

	// Reminders returns the live reminders of the task, active or
	// disabled, for the recipient, or for every recipient when it is zero,
	// by creation time and then ID. Done and canceled ones stay in the
	// store, for the notification actions that name their occurrences
	// ([ReadTx.Reminder]), but no task shows them.
	Reminders(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID) ([]domain.Reminder, error)
	// Reminder returns a reminder in any state, and [ErrNotFound] for an
	// ID the workspace does not have.
	Reminder(ctx context.Context, ws domain.WorkspaceID, id domain.ReminderID) (domain.Reminder, error)
	// ReviewCondition reads the stable review for the task and recipient.
	ReviewCondition(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID,
	) (domain.ReviewCondition, bool, error)
	// Reviews lists the recipient's conditions in ID order after the cursor.
	Reviews(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, after domain.ReviewConditionID,
		limit int) ([]domain.ReviewCondition, error)
	// ReviewsToCheck lists active reviews with a source and no check for their current revision.
	ReviewsToCheck(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, through time.Time,
		limit int) ([]domain.ReviewCondition, error)
	// ReviewTimes returns the pending review instants for one page of tasks.
	ReviewTimes(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID,
		tasks []domain.TaskID) (map[domain.TaskID]time.Time, error)
	// MatchingReviews returns a bounded page of the waiting reviews for a
	// verified event, by ID, after the given one.
	MatchingReviews(
		ctx context.Context, event ReviewObservation, after domain.ReviewConditionID, limit int,
	) ([]domain.ReviewCondition, error)
	// OpenReviewsOnTask returns waiting reviews of the task for its lifecycle.
	OpenReviewsOnTask(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ReviewCondition, error)
	// ReviewForReminder finds the condition that owns the reminder plan.
	ReviewForReminder(ctx context.Context, ws domain.WorkspaceID, reminder domain.ReminderID) (domain.ReviewCondition, bool, error)
	// Occurrence returns a stored occurrence, of any generation, with the
	// reminder and the task it belongs to, and [ErrNotFound] for an ID the
	// workspace does not have.
	Occurrence(ctx context.Context, ws domain.WorkspaceID, id domain.OccurrenceID) (StoredOccurrence, error)
	// PassedReminders returns up to limit active reminders of the
	// workspace with an ID after the cursor after (zero for the first)
	// whose instant is at or before by and which have no open occurrence,
	// by ID.
	PassedReminders(ctx context.Context, ws domain.WorkspaceID, by time.Time, after domain.ReminderID, limit int) ([]domain.Reminder, error)

	// Channel returns a notification channel with its state, or an error
	// classified [ErrNotFound].
	Channel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID) (StoredChannel, error)
	// Channels returns the channels of ws with their states, by name.
	Channels(ctx context.Context, ws domain.WorkspaceID) ([]StoredChannel, error)
	// ChannelRefusals returns how many updates the channel refused, by
	// reason.
	ChannelRefusals(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID) ([]RefusalCount, error)
	// ChannelDelivery returns the delivery with the key, and whether
	// there is one.
	ChannelDelivery(ctx context.Context, key DeliveryKey) (ChannelDelivery, bool, error)
	// DigestCandidates selects an unseen page, or rechecks a fixed manifest without exposing it.
	DigestCandidates(ctx context.Context, q DigestQuery) ([]ContextChange, error)

	// OpenChannelDeliveries returns up to limit deliveries of ws in the
	// state, scheduled or attempted, whose next decision is due at or
	// before by, the earliest first.
	OpenChannelDeliveries(ctx context.Context, ws domain.WorkspaceID, state domain.DeliveryState, by time.Time, limit int) (
		[]ChannelDelivery, error)
	// UnplannedAlerts lists the latest due alerts for a channel within
	// the delivery horizon, excluding existing deliveries before limiting.
	UnplannedAlerts(ctx context.Context, ch domain.Channel, now time.Time, limit int) ([]PendingAlert, error)
	// PendingAlerts returns up to limit open occurrences, pending or
	// snoozed, of the recipient's reminders in ws, on one side of the
	// instant at: [AlertsDue] are the ones that alert at or before it,
	// the latest first, and [AlertsUpcoming] the ones that alert after
	// it, the earliest first. Occurrences that alert at the same time go
	// by ID, in the same direction.
	PendingAlerts(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, at time.Time, side AlertSide, limit int) (
		[]PendingAlert, error)
}

// StoredOccurrence is an occurrence as the store keeps it, with the
// reminder and the task it belongs to.
type StoredOccurrence struct {
	Reminder domain.ReminderID
	Task     domain.TaskID
	domain.OccurrenceRecord
}

// AlertSide is a side of an instant that open alerts are listed on.
type AlertSide int

// The sides of an alert listing.
const (
	// AlertsUpcoming are the alerts after the instant.
	AlertsUpcoming AlertSide = iota
	// AlertsDue are the alerts at or before the instant.
	AlertsDue
)

// PendingAlert is an open occurrence with what a device needs to show its
// alert: the title of its task and whether a snooze created its reminder.
type PendingAlert struct {
	StoredOccurrence
	Title    string
	BySnooze bool
}

// Tx reads and writes within a transaction.
type Tx interface {
	SaveAssistancePolicy(ctx context.Context, p AssistancePolicy) error
	SaveGuide(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID, fingerprint [32]byte, g GuideChoice) error
	AppendAttention(ctx context.Context, q AttentionQuery, r AttentionRule) error
	SaveProcessing(ctx context.Context, work *EvidenceWork, now time.Time) error
	DeferProcessing(ctx context.Context, ws domain.WorkspaceID, id string, now time.Time) error
	ReadTx
	// InsertFlowVersion writes a new immutable draft after its fixture replay.
	InsertFlowVersion(ctx context.Context, v FlowVersion) error
	// SetFlowShadow records the shadow proof for an existing version.
	SetFlowShadow(ctx context.Context, v FlowVersion, proof flows.Proof) error
	// WriteFlowHead inserts or replaces a selection at its expected revision.
	WriteFlowHead(ctx context.Context, head FlowHead, expected domain.Revision) error
	// BindActiveFlow changes which scope receives a flow's selected version.
	BindActiveFlow(ctx context.Context, scope FlowScope, id string, version int64) error
	// RecordFlowEvaluation stores one outcome per flow and evidence revision.
	RecordFlowEvaluation(ctx context.Context, run FlowEvaluation) error
	// InsertTask stores a new task. A task ID that is already taken is
	// reported with [ErrDuplicate], and one of a purged task with
	// [ErrPurged].
	InsertTask(ctx context.Context, t domain.Task) error
	// UpdateTask replaces the stored task when its revision is still
	// expected, and reports [ErrRevisionConflict] otherwise.
	UpdateTask(ctx context.Context, t domain.Task, expected domain.Revision) error
	// BumpCommitSeq increments the workspace's change sequence and returns
	// the new value.
	BumpCommitSeq(ctx context.Context, ws domain.WorkspaceID) (int64, error)
	// RecordChanges stores the change records of one commit.
	RecordChanges(ctx context.Context, records []ChangeRecord) error
	// SaveReceipt stores a new receipt.
	SaveReceipt(ctx context.Context, r Receipt) error
	// InsertAudit stores an audit record, with a repeat count of 1 and its
	// creation time as the last-seen time.
	InsertAudit(ctx context.Context, r AuditRecord) error
	// RepeatDenial counts the denial r in the latest audit record of a
	// denial with the same MCP client, command type, reason, build ID and
	// target (the affected set) that was last seen at or after since, and
	// returns that record's ID and whether there was one: the record's
	// repeat count grows by one and its last-seen time becomes the later
	// of its own and r's creation time. The store looks the record up
	// through an index.
	//
	// The caller inserts r when there was none. Reading and then inserting
	// is correct only under a single writer, which SQLite is: with
	// concurrent writers, as a PostgreSQL store has, two transactions can
	// both find no record and both insert one, so such a store needs a
	// lock on the client or a unique partial index on the key.
	RepeatDenial(ctx context.Context, r AuditRecord, since time.Time) (domain.AuditID, bool, error)
	// CountDenials counts n more denials in the audit record id of a
	// denial: its repeat count grows by n and its last-seen time becomes
	// the later of its own and last. A record that does not exist, or is
	// not a denial's, is reported with [ErrNotFound].
	CountDenials(ctx context.Context, id domain.AuditID, n int, last time.Time) error
	// DenialRecords counts the audit records of denials of the MCP client
	// created at or after since. The store counts through an index.
	DenialRecords(ctx context.Context, client domain.ClientID, since time.Time) (int, error)
	// EnqueueEffect stores a pending side-effect intent, which runs only
	// if the transaction commits (docs/architecture.md §4), and reports
	// whether it did: an effect whose dedupe key the workspace has queued
	// already is not queued again, and that is not an error. It refuses an
	// effect that fails [Effect.Validate]; any other conflict, such as an
	// effect ID in use, is an error without a class.
	EnqueueEffect(ctx context.Context, e Effect) (queued bool, err error)
	// InsertClient stores a new MCP client. An active client with the same
	// name is reported with [ErrDuplicate].
	InsertClient(ctx context.Context, c Client) error
	// UpdateClient replaces the stored MCP client with the same ID.
	UpdateClient(ctx context.Context, c Client) error
	// InsertOrganization stores a new organization. An ID that is already
	// taken, or a name key the workspace has, is reported with
	// [ErrDuplicate].
	InsertOrganization(ctx context.Context, o domain.Organization) error
	// UpdateOrganization replaces the stored organization when its
	// revision is still expected, and reports [ErrRevisionConflict]
	// otherwise.
	UpdateOrganization(ctx context.Context, o domain.Organization, expected domain.Revision) error
	// InsertGroup stores a new group. An ID that is already taken, or a
	// name key that a non-deleted group with the same parent has, is
	// reported with [ErrDuplicate].
	InsertGroup(ctx context.Context, g domain.Group) error
	// UpdateGroup replaces the stored group when its revision is still
	// expected, and reports [ErrRevisionConflict] otherwise.
	UpdateGroup(ctx context.Context, g domain.Group, expected domain.Revision) error
	// InsertProvenanceEdge stores a new provenance edge. The store never
	// changes one, and removes one only with its purged task
	// ([Tx.PurgeTasks]).
	InsertProvenanceEdge(ctx context.Context, e domain.ProvenanceEdge) error
	// SaveFieldOverride stores the override, replacing the one the task
	// has for the field.
	SaveFieldOverride(ctx context.Context, o domain.FieldOverride) error
	// DeleteFieldOverride removes the task's override of the field, if it
	// has one.
	DeleteFieldOverride(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, field string) error
	// PurgeTasks removes the deleted tasks of ws, each of which must still
	// be at its revision, with the records that refer to them: their
	// contact relations, their links, their provenance edges, their field
	// overrides, the source origins that only those named and the stored
	// results that hold them. The contacts themselves stay. It records
	// each ID in the deleted-ID ledger with the revision after the task's
	// last, so a later insert of the ID fails with [ErrPurged]. A task
	// that is not deleted, or not at its revision, is refused with
	// [ErrRevisionConflict]. The cost of pruning the stored results does
	// not grow with the number of tasks: one indexed statement covers
	// them all.
	PurgeTasks(ctx context.Context, ws domain.WorkspaceID, tasks []domain.Task, at time.Time) error
	// InsertReminder stores a new reminder with its current occurrence.
	InsertReminder(ctx context.Context, r domain.Reminder) error
	// UpdateReminder replaces the stored reminder when its revision is
	// still expected, and stores its current occurrence, new or changed;
	// it reports [ErrRevisionConflict] otherwise. An open occurrence that
	// is no longer the current one is superseded.
	UpdateReminder(ctx context.Context, r domain.Reminder, expected domain.Revision) error
	// AppendContextChange records a material change to one scope's knowledge.
	AppendContextChange(ctx context.Context, item *domain.ContextItem) error
	// AppendEvidenceContextChanges signals the active interpretations affected
	// by a source revision without changing their statements.
	AppendEvidenceContextChanges(ctx context.Context, ws domain.WorkspaceID, source domain.EvidenceRef, at time.Time) error
	// ExposeContextChange records one exact result offered to its principal.
	ExposeContextChange(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID, sequence int64, at time.Time) error
	// MarkContextChangeSeen acknowledges one exposed change in the selected scope.
	RecordContextFeedback(ctx context.Context, q ContextChangeQuery, id int64, d FeedbackDecision, now time.Time) error
	MarkContextChangeSeen(ctx context.Context, q ContextChangeQuery, sequence int64, at time.Time) (bool, error)
	// SaveReview stores the next revision of a review condition.
	SaveReview(ctx context.Context, r domain.ReviewCondition) error
	// RecordReviewSourceCheck marks the one scheduling decision for the review revision.
	RecordReviewSourceCheck(ctx context.Context, r *domain.ReviewCondition, at time.Time) error
	// SaveCurrentContext stores the current context: a new one when
	// expected is 0, and otherwise in place of the stored one when its
	// revision is still expected, reporting [ErrRevisionConflict] when it
	// is not.
	SaveCurrentContext(ctx context.Context, c domain.CurrentContext, expected domain.Revision) error
	// InsertContact stores a new contact and its methods. A contact ID
	// or a method ID that is taken is reported with [ErrDuplicate].
	InsertContact(ctx context.Context, c domain.Contact) error
	// UpdateContact replaces a contact and its methods if it is still at
	// the expected revision, or reports [ErrRevisionConflict].
	UpdateContact(ctx context.Context, c domain.Contact, expected domain.Revision) error
	// DeleteContact removes a contact and its methods if it is still at
	// the expected revision, and reports [ErrRevisionConflict] otherwise.
	// No task may relate the contact.
	DeleteContact(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID, expected domain.Revision) error
	// InsertTaskContact stores a new relation of a contact to a task. A
	// taken ID, or a contact the task already has in the role, is
	// reported with [ErrDuplicate].
	InsertTaskContact(ctx context.Context, c domain.TaskContact) error
	// PlaceTaskContact saves the sort key of a stored relation.
	PlaceTaskContact(ctx context.Context, c domain.TaskContact) error
	// DeleteTaskContact removes a relation of a contact to the task, or
	// reports [ErrNotFound].
	DeleteTaskContact(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskContactID) error
	// InsertTaskLink stores a new link. A taken ID is reported with
	// [ErrDuplicate].
	InsertTaskLink(ctx context.Context, l domain.TaskLink) error
	// UpdateTaskLink saves the label, the sort key and the update time of
	// a stored link.
	UpdateTaskLink(ctx context.Context, l domain.TaskLink) error
	// DeleteTaskLink removes a link of the task, or reports [ErrNotFound].
	DeleteTaskLink(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskLinkID) error

	// The records of source collection.

	// SaveSourceProgress stores the position of the collection of the
	// connection's resource, in place of the one it had.
	SaveSourceProgress(
		ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, p contract.Progress, at time.Time,
	) error
	// SaveEvidence stores the evidence, in place of the one with its ID.
	// A second piece of evidence of one source object in a connection is
	// reported with [ErrDuplicate].
	SaveEvidence(ctx context.Context, e Evidence) error
	// RecordEvidenceRevision appends the snapshot of a material change.
	RecordEvidenceRevision(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID, r EvidenceRevision) error
	// AppendContextItem saves one immutable version and advances its head.
	AppendContextItem(ctx context.Context, item domain.ContextItem) error
	// RecordEvidenceVersion puts the version of the source object on
	// record for the connection. A version already on record stays as it
	// is.
	RecordEvidenceVersion(
		ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string, at time.Time,
	) error
	// InsertSourceOrigin stores a new source origin. The store never
	// changes one, and removes one only with the purged task that alone
	// names it ([Tx.PurgeTasks]).
	InsertSourceOrigin(ctx context.Context, o domain.SourceOrigin) error
	// InsertProposal stores a new capture proposal. An ID or a
	// deduplication key that is taken is reported with [ErrDuplicate].
	InsertProposal(ctx context.Context, p domain.CaptureProposal) error
	// UpdateProposal replaces the stored proposal when its revision is
	// still expected, and reports [ErrRevisionConflict] otherwise.
	UpdateProposal(ctx context.Context, p domain.CaptureProposal, expected domain.Revision) error
	// RecordTaskIdentity appends one merge or split decision.
	RecordTaskIdentity(ctx context.Context, d TaskIdentityDecision) error
	// InsertProposalCandidate starts a reviewed identity for related proposals.
	InsertProposalCandidate(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalCandidateID) error
	// RecordProposalIdentity appends an association or separation decision.
	RecordProposalIdentity(ctx context.Context, decision ProposalIdentityDecision) error
	// BindProposalCandidate records the existing canonical task for the candidate.
	BindProposalCandidate(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalCandidateID, task domain.TaskID) error
	// SaveSourceSchedule stores the schedule of its scope, in place of the
	// one it had. The scope must be a selected resource of the connection.
	SaveSourceSchedule(ctx context.Context, s SourceSchedule) error
	// SaveSourceRun stores the run, in place of the one with its ID. Its
	// scope must have a schedule.
	SaveSourceRun(ctx context.Context, r SourceRun) error
	// TrimSourceRuns removes the finished runs of the connection's
	// resource beyond the latest keep started; a running one stays.
	TrimSourceRuns(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, keep int) error

	// The source access and credential records. Credential management
	// (P1-14) adds their updates.

	// InsertSourceAccessProfile stores a new source access profile with
	// its capabilities. An ID that is already taken is reported with
	// [ErrDuplicate].
	InsertSourceAccessProfile(ctx context.Context, p domain.SourceAccessProfile) error
	// InsertSourceConnection stores a new source connection with its
	// selected resources. An ID that is already taken is reported with
	// [ErrDuplicate]; a connection whose access profile is missing or has
	// another owner, personal or another organization, is refused.
	InsertSourceConnection(ctx context.Context, c domain.SourceConnection) error
	// InsertCredentialEligibility stores a new credential eligibility with
	// its models and endpoints. An ID that is already taken is reported
	// with [ErrDuplicate]; an execution principal that is not a member of
	// the workspace is refused.
	InsertCredentialEligibility(ctx context.Context, c domain.CredentialEligibility) error
	// InsertManagedCredential stores the control and the health of a
	// credential whose eligibility is stored. A credential that has a
	// control, or a secret reference in use, is reported with
	// [ErrDuplicate].
	InsertManagedCredential(ctx context.Context, m ManagedCredential) error
	// UpdateCredentialBudget replaces the stored budget if it is still at
	// the expected revision, or reports [ErrRevisionConflict].
	UpdateCredentialBudget(ctx context.Context, b domain.CredentialBudget, expected domain.Revision) error
	// InsertInferenceRun stores a new run; a taken ID is [ErrDuplicate].
	InsertInferenceRun(ctx context.Context, r domain.InferenceRun) error
	// UpdateInferenceRun replaces the stored run if it is still at the
	// expected revision, or reports [ErrRevisionConflict].
	UpdateInferenceRun(ctx context.Context, r domain.InferenceRun, expected domain.Revision) error
	// InsertReservation stores a new open reservation.
	InsertReservation(ctx context.Context, r domain.Reservation) error
	// SettleReservation stores the settlement of a reservation that is
	// still open, or reports [ErrRevisionConflict] when it is not.
	SettleReservation(ctx context.Context, r domain.Reservation) error
	// SaveCachedAnalysis saves the decision and bounds the workspace cache.
	SaveCachedAnalysis(ctx context.Context, ws domain.WorkspaceID, key AnalysisCacheKey, result CachedAnalysis, at time.Time) error
	// UpdateCredentialControl replaces the stored control when its
	// revision is still expected, and reports [ErrRevisionConflict]
	// otherwise.
	UpdateCredentialControl(ctx context.Context, c domain.CredentialControl, expected domain.Revision) error
	// UpdateCredentialHealth replaces the stored health when its revision
	// is still expected, and reports [ErrRevisionConflict] otherwise.
	UpdateCredentialHealth(ctx context.Context, h domain.CredentialHealth, expected domain.Revision) error

	// InsertChannel stores a new channel with the state of one that
	// never ran ([domain.NewChannelState]). An ID or a name the workspace
	// has is reported with [ErrDuplicate].
	InsertChannel(ctx context.Context, c domain.Channel) error
	// UpdateChannel replaces the settings of the stored channel when its
	// revision is still expected, and reports [ErrRevisionConflict]
	// otherwise, and [ErrDuplicate] for a name the workspace has. It
	// leaves the channel's state as it is.
	UpdateChannel(ctx context.Context, c domain.Channel, expected domain.Revision) error
	// SaveChannelState replaces the state of the channel, which has no
	// revision; an unknown channel is [ErrNotFound].
	SaveChannelState(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, s domain.ChannelState) error
	// DeleteChannel removes the channel with its state and its counts of
	// refused updates when its revision is still expected, and reports
	// [ErrRevisionConflict] otherwise.
	DeleteChannel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, expected domain.Revision) error
	// CountChannelRefusal counts one more update the channel refused for
	// the reason at the time.
	CountChannelRefusal(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, reason domain.UpdateRefusal, at time.Time) error
	// SaveChannelDelivery stores the delivery, in place of the one with
	// its key if there is one. [Tx.DeleteChannel] and [Tx.PurgeTasks]
	// remove the deliveries of their channel and tasks.
	SaveChannelDelivery(ctx context.Context, d ChannelDelivery) error
}

// ManagedCredential is what the user manages of an inference credential,
// what the attempts showed of it and its budget.
type ManagedCredential struct {
	Control domain.CredentialControl
	Health  domain.CredentialHealth
	Budget  domain.CredentialBudget
}

// Clock reads the current time and makes the timers that end the bursts
// of repeated denials ([Service.Close]). [clock.Real] is the clock of a
// running core.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) clock.Timer
}

// IDSource creates random UUIDs.
type IDSource interface {
	NewUUID() (uuid.UUID, error)
}

// Actor is the principal a command runs as. The transport binds it from the
// connection; it is never taken from a request body.
type Actor struct {
	Principal domain.PrincipalID
	// Client is the registered MCP client the principal acts through, or
	// zero when the principal acts directly, as the owner's CLI does. Only
	// [Service.AuthenticateClient] returns an actor with a client.
	Client domain.ClientID
	// LocalClient is the name a local program acting for the principal
	// gave for itself, such as "taskline-cli", or "" when unknown. The
	// audit records of its commands keep it; it grants nothing. An actor
	// with an MCP client is audited under the client's registered name.
	LocalClient string
	// channel is the notification channel the principal acts through,
	// which only [Service.ReceiveChannelUpdate] sets, after it verified
	// the channel's peer.
	channel channelRef
	// token is the hash of the token the client authenticated with. Its
	// requests are refused once the client's token changes, so a rotation
	// takes effect at once.
	token domain.ClientTokenHash
}

// Config holds the dependencies of a [Service].
type Config struct {
	// ReplicaIDs derives stable identifiers from a workspace receipt and
	// the purpose of the new ID. Only a server and its projections set it.
	ReplicaIDs func(seed string) IDSource
	Store      Store
	Clock      Clock
	IDs        IDSource
	// Lineage is the authority lineage receipts are keyed by. In P1 it is
	// the store identity (docs/data-model.md, CommandReceipt).
	Lineage string
	// Tokens keeps the token files of MCP clients. Without it the client
	// commands fail.
	Tokens TokenFiles
	// Random is the source of client tokens; nil means crypto/rand.
	Random io.Reader
	// Version is the application version and BuildID the build ID of the
	// running build; audit records keep both.
	Version string
	BuildID string
	// Logger receives the audit log of MCP clients: every change the owner
	// makes to one, and every refused token of a registered one. It never
	// receives a token. It also receives each date deadline that
	// [Service.ReconcileDeadlines] could not derive again. Nil discards it.
	Logger *slog.Logger
	// Zones loads the time zones of deadlines. Without it a command that
	// sets a date or datetime deadline fails.
	Zones domain.Zones
	// Publisher learns of each commit that changed something, after it
	// is durable, such as a [Hub] that pushes it to subscribers. Nil
	// publishes nothing.
	Publisher Publisher
	// Secrets keeps the keys of managed credentials. Without it the
	// commands that store a key fail.
	Secrets CredentialSecrets
	// HealthPolicy is how credential failures back off; a policy that
	// fails [domain.HealthPolicy.Check], the zero one included, means
	// [domain.DefaultHealthPolicy].
	HealthPolicy domain.HealthPolicy
}

// CredentialSecrets keeps the key of each managed credential under the
// reference its control holds. The core's wiring adapts its secret store
// to it; the command layer never reads a key back. Put stores the key in
// place of any value the reference held, and Delete of a reference
// without a value is no error. List returns every reference that holds a
// key, so that [Service.SweepCredentialSecrets] finds the keys no
// credential names.
type CredentialSecrets interface {
	Put(ctx context.Context, ref string, key []byte) error
	Delete(ctx context.Context, ref string) error
	List(ctx context.Context) ([]string, error)
}

// Service runs commands and queries.
type Service struct {
	replicaIDs func(seed string) IDSource
	store      Store
	clock      Clock
	ids        IDSource
	lineage    string
	tokens     TokenFiles
	random     io.Reader
	log        *slog.Logger
	zones      domain.Zones
	version    string
	buildID    string
	// publisher learns of every commit that changed something.
	publisher Publisher
	secrets   CredentialSecrets
	health    domain.HealthPolicy
	// clients serializes the commands that change a token file, so the
	// file always holds the token whose hash committed last.
	clients sync.Mutex
	// denials holds the bursts of repeated denials that are not written
	// yet.
	denials denialBursts
}

// New returns a Service.
func New(cfg Config) *Service {
	random := cfg.Random
	if random == nil {
		random = rand.Reader
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{
		replicaIDs: cfg.ReplicaIDs,
		store:      cfg.Store, clock: cfg.Clock, ids: cfg.IDs, lineage: cfg.Lineage, tokens: cfg.Tokens, random: random, log: log,
		version: cfg.Version, buildID: cfg.BuildID, zones: cfg.Zones, publisher: cfg.Publisher,
		secrets: cfg.Secrets, health: cfg.HealthPolicy,
		denials: denialBursts{bursts: map[denialKey]*burst{}, stop: make(chan struct{})},
	}
}

func (s *Service) now() time.Time { return domain.Instant(s.clock.Now()) }

// authorize checks that the actor may use the workspace with the scopes in
// need, and returns the actor's MCP client, if any. A workspace the actor
// cannot use is reported as not found, so the answer does not reveal
// whether it exists.
func authorize(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, actor Actor, need domain.Scopes) (Client, error) {
	c, err := checkClient(ctx, tx, actor, need)
	if err != nil {
		return Client{}, err
	}
	if channelErr := actor.channel.check(ctx, tx, ws); channelErr != nil {
		return Client{}, channelErr
	}
	ok, err := tx.IsMember(ctx, ws, actor.Principal)
	if err != nil {
		return Client{}, err
	}
	if !ok {
		return Client{}, errNotFound("workspace")
	}
	return c, nil
}

// Workspaces lists the workspaces the actor belongs to. Any active client
// may list them: an admin client holds no read scope, and binds a
// workspace at hello all the same.
func (s *Service) Workspaces(ctx context.Context, actor Actor) ([]domain.WorkspaceID, error) {
	var out []domain.WorkspaceID
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := checkClient(ctx, tx, actor, 0); err != nil {
			return err
		}
		ws, err := tx.Workspaces(ctx, actor.Principal)
		out = ws
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
