package domain

import (
	"errors"
	"uuid"

	"github.com/go-extras/errx"
)

// ErrInvalidID classifies a string or UUID that is not an acceptable
// identifier. The caller knows which field it came from and reports it with
// [Invalid] and [ReasonInvalidID].
var ErrInvalidID = errx.NewSentinel("invalid identifier")

// ID identifies an entity of the kind K. Entity IDs are random UUIDv4 values
// created before the first command that uses them (docs/data-model.md §2).
// The zero ID is not a valid identifier; constructors never return it
// without an error.
type ID[K any] struct{ u uuid.UUID }

type (
	taskTag        struct{}
	workspaceTag   struct{}
	principalTag   struct{}
	clientTag      struct{}
	auditTag       struct{}
	effectTag      struct{}
	orgTag         struct{}
	groupTag       struct{}
	originTag      struct{}
	edgeTag        struct{}
	reminderTag    struct{}
	occurTag       struct{}
	contactTag     struct{}
	methodTag      struct{}
	relationTag    struct{}
	linkTag        struct{}
	evidenceTag    struct{}
	proposalTag    struct{}
	candidateTag   struct{}
	contextItemTag struct{}
	reviewTag      struct{}
	flowTag        struct{}
	sourceRunTag   struct{}
)

// Identifier kinds. A distinct type per kind keeps a task ID from being
// passed where a workspace ID is expected.
type (
	// TaskID identifies a task.
	TaskID = ID[taskTag]
	// WorkspaceID identifies a workspace.
	WorkspaceID = ID[workspaceTag]
	// PrincipalID identifies a person or service identity.
	PrincipalID = ID[principalTag]
	// ClientID identifies a registered MCP client. Registering a name again
	// after a revocation creates a client with a new ID, so the audit
	// records of the old client stay apart from the new one.
	ClientID = ID[clientTag]
	// AuditID identifies an audit record.
	AuditID = ID[auditTag]
	// EffectID identifies a durable side-effect intent in the outbox.
	EffectID = ID[effectTag]
	// OrganizationID identifies an organization. It is never reused: an
	// organization keeps it through every rename.
	OrganizationID = ID[orgTag]
	// GroupID identifies a group.
	GroupID = ID[groupTag]
	// SourceOriginID identifies an immutable source origin.
	SourceOriginID = ID[originTag]
	// ProvenanceEdgeID identifies a provenance edge.
	ProvenanceEdgeID = ID[edgeTag]
	// ReminderID identifies a reminder.
	ReminderID = ID[reminderTag]
	// OccurrenceID identifies one occurrence of a reminder.
	OccurrenceID = ID[occurTag]
	// ContactID identifies a contact.
	ContactID = ID[contactTag]
	// ContactMethodID identifies one method of a contact.
	ContactMethodID = ID[methodTag]
	// TaskContactID identifies the relation of a contact to a task.
	TaskContactID = ID[relationTag]
	// TaskLinkID identifies a link of a task.
	TaskLinkID = ID[linkTag]
	// EvidenceID identifies the evidence collected of one source object.
	EvidenceID = ID[evidenceTag]
	// ProposalID identifies a capture proposal.
	ProposalID = ID[proposalTag]
	// ProposalCandidateID identifies a reviewed set of proposals for one possible obligation.
	ProposalCandidateID = ID[candidateTag]
	// ContextItemID identifies a versioned fact or decision.
	ContextItemID = ID[contextItemTag]
	// ReviewConditionID identifies the review plan of a task for a recipient.
	ReviewConditionID = ID[reviewTag]
	// FlowRecordID identifies a versioned flow in the change feed.
	FlowRecordID = ID[flowTag]
	// SourceRunID identifies one attempt of a scheduled source scan.
	SourceRunID = ID[sourceRunTag]
)

// String returns the lowercase canonical form, or "" for the zero ID.
func (id ID[K]) String() string {
	if id.IsZero() {
		return ""
	}
	return id.u.String()
}

// IsZero reports whether id is the zero ID.
func (id ID[K]) IsZero() bool { return id.u == uuid.Nil() }

// UUID returns the underlying UUID.
func (id ID[K]) UUID() uuid.UUID { return id.u }

// ParseTaskID parses a lowercase canonical UUIDv4 string.
func ParseTaskID(s string) (TaskID, error) { return parseID[taskTag](s) }

// ParseWorkspaceID parses a lowercase canonical UUIDv4 string.
func ParseWorkspaceID(s string) (WorkspaceID, error) { return parseID[workspaceTag](s) }

// ParsePrincipalID parses a lowercase canonical UUIDv4 string.
func ParsePrincipalID(s string) (PrincipalID, error) { return parseID[principalTag](s) }

// TaskIDFrom checks that u is a UUIDv4 and returns it as a task ID.
func TaskIDFrom(u uuid.UUID) (TaskID, error) { return idFrom[taskTag](u) }

// WorkspaceIDFrom checks that u is a UUIDv4 and returns it as a workspace ID.
func WorkspaceIDFrom(u uuid.UUID) (WorkspaceID, error) { return idFrom[workspaceTag](u) }

// PrincipalIDFrom checks that u is a UUIDv4 and returns it as a principal ID.
func PrincipalIDFrom(u uuid.UUID) (PrincipalID, error) { return idFrom[principalTag](u) }

// ParseClientID parses a lowercase canonical UUIDv4 string.
func ParseClientID(s string) (ClientID, error) { return parseID[clientTag](s) }

// ClientIDFrom checks that u is a UUIDv4 and returns it as a client ID.
func ClientIDFrom(u uuid.UUID) (ClientID, error) { return idFrom[clientTag](u) }

// AuditIDFrom checks that u is a UUIDv4 and returns it as an audit record ID.
func AuditIDFrom(u uuid.UUID) (AuditID, error) { return idFrom[auditTag](u) }

// ParseAuditID parses a lowercase canonical UUIDv4 string as an audit
// record ID.
func ParseAuditID(s string) (AuditID, error) { return parseID[auditTag](s) }

// EffectIDFrom checks that u is a UUIDv4 and returns it as an effect ID.
func EffectIDFrom(u uuid.UUID) (EffectID, error) { return idFrom[effectTag](u) }

// ParseOrganizationID parses a lowercase canonical UUIDv4 string.
func ParseOrganizationID(s string) (OrganizationID, error) { return parseID[orgTag](s) }

// OrganizationIDFrom checks that u is a UUIDv4 and returns it as an
// organization ID.
func OrganizationIDFrom(u uuid.UUID) (OrganizationID, error) { return idFrom[orgTag](u) }

// ParseGroupID parses a lowercase canonical UUIDv4 string.
func ParseGroupID(s string) (GroupID, error) { return parseID[groupTag](s) }

// GroupIDFrom checks that u is a UUIDv4 and returns it as a group ID.
func GroupIDFrom(u uuid.UUID) (GroupID, error) { return idFrom[groupTag](u) }

// ParseSourceOriginID parses a lowercase canonical UUIDv4 string.
func ParseSourceOriginID(s string) (SourceOriginID, error) { return parseID[originTag](s) }

// SourceOriginIDFrom checks that u is a UUIDv4 and returns it as a source
// origin ID.
func SourceOriginIDFrom(u uuid.UUID) (SourceOriginID, error) { return idFrom[originTag](u) }

// ParseProvenanceEdgeID parses a lowercase canonical UUIDv4 string.
func ParseProvenanceEdgeID(s string) (ProvenanceEdgeID, error) { return parseID[edgeTag](s) }

// ProvenanceEdgeIDFrom checks that u is a UUIDv4 and returns it as a
// provenance edge ID.
func ProvenanceEdgeIDFrom(u uuid.UUID) (ProvenanceEdgeID, error) { return idFrom[edgeTag](u) }

// ParseContactID parses a lowercase canonical UUIDv4 string.
func ParseContactID(s string) (ContactID, error) { return parseID[contactTag](s) }

// ContactIDFrom checks that u is a UUIDv4 and returns it as a contact ID.
func ContactIDFrom(u uuid.UUID) (ContactID, error) { return idFrom[contactTag](u) }

// ParseContactMethodID parses a lowercase canonical UUIDv4 string.
func ParseContactMethodID(s string) (ContactMethodID, error) { return parseID[methodTag](s) }

// ContactMethodIDFrom checks that u is a UUIDv4 and returns it as a
// contact method ID.
func ContactMethodIDFrom(u uuid.UUID) (ContactMethodID, error) { return idFrom[methodTag](u) }

// ParseTaskContactID parses a lowercase canonical UUIDv4 string.
func ParseTaskContactID(s string) (TaskContactID, error) { return parseID[relationTag](s) }

// TaskContactIDFrom checks that u is a UUIDv4 and returns it as a task
// contact ID.
func TaskContactIDFrom(u uuid.UUID) (TaskContactID, error) { return idFrom[relationTag](u) }

// ParseTaskLinkID parses a lowercase canonical UUIDv4 string.
func ParseTaskLinkID(s string) (TaskLinkID, error) { return parseID[linkTag](s) }

// TaskLinkIDFrom checks that u is a UUIDv4 and returns it as a task link
// ID.
func TaskLinkIDFrom(u uuid.UUID) (TaskLinkID, error) { return idFrom[linkTag](u) }

func parseID[K any](s string) (ID[K], error) {
	u, err := parseCanonical(s)
	if err != nil {
		return ID[K]{}, err
	}
	return idFrom[K](u)
}

func idFrom[K any](u uuid.UUID) (ID[K], error) {
	if version(u) != 4 || !hasRFC9562Variant(u) {
		return ID[K]{}, errx.Classify(errors.New("the identifier is not a version 4 UUID"), ErrInvalidID)
	}
	return ID[K]{u: u}, nil
}

// parseCanonical accepts only the 36-character lowercase hyphenated form.
// The uuid.Parse function also accepts braces, a urn:uuid: prefix, uppercase and missing
// hyphens; two spellings of one ID would break equality in storage and in
// idempotency hashes.
func parseCanonical(s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil || u.String() != s {
		return uuid.Nil(), errx.Classify(errors.New("the identifier is not a lowercase canonical UUID"), ErrInvalidID)
	}
	if u == uuid.Nil() {
		return uuid.Nil(), errx.Classify(errors.New("the identifier is the nil UUID"), ErrInvalidID)
	}
	return u, nil
}

// version returns the version field, the high nibble of octet 6 (RFC 9562
// §4.2). The standard uuid package does not expose it.
func version(u uuid.UUID) byte { return u[6] >> 4 }

// hasRFC9562Variant reports whether the variant field, the two high bits of
// octet 8, is 0b10 (RFC 9562 §4.1).
func hasRFC9562Variant(u uuid.UUID) bool { return u[8]&0xc0 == 0x80 }

// IdempotencyKey is the caller-generated UUID that identifies one logical
// command across retries (docs/architecture.md §4). Any UUID version with the
// RFC 9562 variant is accepted, so clients can use version 4 or version 7.
type IdempotencyKey struct{ u uuid.UUID }

// ParseIdempotencyKey parses a lowercase canonical UUID string.
func ParseIdempotencyKey(s string) (IdempotencyKey, error) {
	u, err := parseCanonical(s)
	if err != nil {
		return IdempotencyKey{}, err
	}
	return IdempotencyKeyFrom(u)
}

// IdempotencyKeyFrom checks that u is a non-nil RFC 9562 UUID.
func IdempotencyKeyFrom(u uuid.UUID) (IdempotencyKey, error) {
	if u == uuid.Nil() || !hasRFC9562Variant(u) {
		return IdempotencyKey{}, errx.Classify(errors.New("the idempotency key is not an RFC 9562 UUID"), ErrInvalidID)
	}
	return IdempotencyKey{u: u}, nil
}

// String returns the lowercase canonical form, or "" for the zero key.
func (k IdempotencyKey) String() string {
	if k.IsZero() {
		return ""
	}
	return k.u.String()
}

// IsZero reports whether k is the zero key.
func (k IdempotencyKey) IsZero() bool { return k.u == uuid.Nil() }

// ParseReminderID parses a lowercase canonical UUIDv4 string.
func ParseReminderID(s string) (ReminderID, error) { return parseID[reminderTag](s) }

// ReminderIDFrom checks that u is a UUIDv4 and returns it as a reminder ID.
func ReminderIDFrom(u uuid.UUID) (ReminderID, error) { return idFrom[reminderTag](u) }

// ParseOccurrenceID parses a lowercase canonical UUIDv4 string.
func ParseOccurrenceID(s string) (OccurrenceID, error) { return parseID[occurTag](s) }

// OccurrenceIDFrom checks that u is a UUIDv4 and returns it as an
// occurrence ID.
func OccurrenceIDFrom(u uuid.UUID) (OccurrenceID, error) { return idFrom[occurTag](u) }

// ParseEvidenceID parses a lowercase canonical UUIDv4 string.
func ParseEvidenceID(s string) (EvidenceID, error) { return parseID[evidenceTag](s) }

// EvidenceIDFrom checks that u is a UUIDv4 and returns it as an evidence
// ID.
func EvidenceIDFrom(u uuid.UUID) (EvidenceID, error) { return idFrom[evidenceTag](u) }

// ParseProposalID parses a lowercase canonical UUIDv4 string.
func ParseProposalID(s string) (ProposalID, error) { return parseID[proposalTag](s) }

// ProposalIDFrom checks that u is a UUIDv4 and returns it as a proposal
// ID.
func ProposalIDFrom(u uuid.UUID) (ProposalID, error) { return idFrom[proposalTag](u) }

// ParseProposalCandidateID parses a lowercase canonical UUIDv4 string.
func ParseProposalCandidateID(s string) (ProposalCandidateID, error) { return parseID[candidateTag](s) }

// ProposalCandidateIDFrom checks and converts a UUIDv4.
func ProposalCandidateIDFrom(u uuid.UUID) (ProposalCandidateID, error) {
	return idFrom[candidateTag](u)
}

// ParseContextItemID parses a lowercase canonical UUIDv4 string.
func ParseContextItemID(s string) (ContextItemID, error) { return parseID[contextItemTag](s) }

// ContextItemIDFrom checks and converts a UUIDv4.
func ContextItemIDFrom(u uuid.UUID) (ContextItemID, error) { return idFrom[contextItemTag](u) }

// ParseReviewConditionID parses a lowercase canonical UUIDv4 string.
func ParseReviewConditionID(s string) (ReviewConditionID, error) { return parseID[reviewTag](s) }

// ReviewConditionIDFrom checks and converts a UUIDv4.
func ReviewConditionIDFrom(u uuid.UUID) (ReviewConditionID, error) { return idFrom[reviewTag](u) }

// ParseFlowRecordID parses a lowercase canonical UUIDv4 string.
func ParseFlowRecordID(s string) (FlowRecordID, error) { return parseID[flowTag](s) }

// FlowRecordIDFrom checks and converts a UUIDv4.
func FlowRecordIDFrom(u uuid.UUID) (FlowRecordID, error) { return idFrom[flowTag](u) }

// ParseSourceRunID parses a lowercase canonical UUIDv4 string.
func ParseSourceRunID(s string) (SourceRunID, error) { return parseID[sourceRunTag](s) }

// SourceRunIDFrom checks that u is a UUIDv4 and returns it as a source run
// ID.
func SourceRunIDFrom(u uuid.UUID) (SourceRunID, error) { return idFrom[sourceRunTag](u) }
