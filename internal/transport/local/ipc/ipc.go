// Package ipc defines version 1 of the local protocol: the JSON-RPC 2.0
// messages that `taskline core serve-local` exchanges with its clients over
// the private Unix socket, one message per newline-terminated frame.
//
// The Go types in this package are the source of truth. The JSON Schema in
// api/ipc/v1 is generated from them, and a test fails when the two differ.
// Constraints that the schema should carry are written in `jsonschema`
// struct tags; types with a fixed set of values list them in an Enum method.
package ipc

import (
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"time"
)

// Protocol limits.
const (
	// MaxFrameSize is the largest frame in bytes, including its newline.
	MaxFrameSize = 1 << 20
	// PageBudget is the encoded size at which a list page ends. A page
	// holds at least one item even when that item alone is larger.
	PageBudget = 512 << 10
	// DefaultTimeout is the deadline of a request that names none.
	DefaultTimeout = 10 * time.Second
	// MaxTimeout is the longest deadline a request may ask for. No method
	// of this version is a long-running maintenance operation.
	MaxTimeout = 10 * time.Second
)

// JSONRPCVersion is the value of the jsonrpc member of every message.
const JSONRPCVersion = "2.0"

// Method names. The first two, hello and drain, keep their meaning in every
// protocol version and are accepted before hello has negotiated one.
const (
	MethodHello         = "hello"
	MethodDrain         = "drain"
	MethodTasksCreate   = "tasks.create"
	MethodTasksUpdate   = "tasks.update"
	MethodTasksList     = "tasks.list"
	MethodTasksGet      = "tasks.get"
	MethodTasksComplete = "tasks.complete"
	// The lifecycle methods of docs/data-model.md §4.
	MethodTasksCancel    = "tasks.cancel"
	MethodTasksReopen    = "tasks.reopen"
	MethodTasksSetStatus = "tasks.set_status"
	MethodTasksArchive   = "tasks.archive"
	MethodTasksUnarchive = "tasks.unarchive"
	MethodTasksDelete    = "tasks.delete"
	MethodTasksRestore   = "tasks.restore"
	// The move method places a task in a group or in Inbox, or reorders
	// it in its list (docs/data-model.md §5).
	MethodTasksMerge = "tasks.merge"
	MethodTasksSplit = "tasks.split"
	MethodTasksMove  = "tasks.move"
	// The assignment method sets a task's organization (docs/data-model.md
	// §8). It applies at once, with no approval step.
	MethodTasksAssignOrganization = "tasks.assign_organization"
	// The clients methods manage registered MCP clients. Only the owner
	// may call them; an MCP client session gets forbidden.
	MethodClientsRegister  = "clients.register"
	MethodClientsList      = "clients.list"
	MethodClientsSetScopes = "clients.set_scopes"
	MethodClientsRotate    = "clients.rotate"
	MethodClientsRevoke    = "clients.revoke"

	// The owner's store operations; they hold every record of the store,
	// so an MCP client session cannot send them.
	MethodStoreBackup = "store.backup"
	MethodStoreExport = "store.export"

	// The reminder methods of docs/data-model.md §7. Snooze and end
	// snooze change the caller's reminders of a task and never the task;
	// acknowledge comes from a notification.
	MethodTasksSnooze          = "tasks.snooze"
	MethodTasksEndSnooze       = "tasks.end_snooze"
	MethodRemindersAcknowledge = "reminders.acknowledge"
	// The methods that plan the caller's reminders of a task, and the
	// listing of the caller's open alerts that a device schedules.
	MethodRemindersCreate = "reminders.create"
	MethodRemindersUpdate = "reminders.update"
	MethodRemindersDelete = "reminders.delete"
	MethodAlertsList      = "alerts.list"
)

// Methods returns every method of this version in a fixed order.
func Methods() []string {
	out := []string{
		MethodHello, MethodDrain, MethodTasksCreate, MethodTasksUpdate, MethodTasksList, MethodTasksGet, MethodTasksSearch,
		MethodTasksComplete,
		MethodTasksCancel, MethodTasksReopen, MethodTasksSetStatus, MethodTasksArchive, MethodTasksUnarchive,
		MethodTasksDelete, MethodTasksRestore, MethodTasksMove, MethodTasksMerge, MethodTasksSplit, MethodTasksAssignOrganization,
		MethodClientsRegister, MethodClientsList, MethodClientsSetScopes, MethodClientsRotate, MethodClientsRevoke,
		MethodChangesList, MethodChangesSubscribe, MethodReplicaStatus, MethodReplicaResolve, MethodAgentsManage,
		MethodOrganizationsCreate, MethodOrganizationsRename, MethodOrganizationsUpdate, MethodOrganizationsList,
		MethodGroupsCreate, MethodGroupsUpdate, MethodGroupsMove, MethodGroupsArchive, MethodGroupsUnarchive, MethodGroupsList,
		MethodGroupsDelete,
		MethodContactsCreate, MethodContactsUpdate, MethodContactsDelete, MethodContactsList, MethodContactsGet,
		MethodTasksAddLink, MethodTasksUpdateLink, MethodTasksRemoveLink, MethodTasksAddContact, MethodTasksRemoveContact,
		MethodContextPark, MethodContextResume, MethodContextGet, MethodContextRecent, MethodContextChanges, MethodContextMarkSeen,
		MethodContextFeedback, MethodAttentionGet, MethodAttentionSet,
		MethodContextItemsGet, MethodContextItemsList, MethodContextItemsRecord,
		MethodReviewsList, MethodReviewsSet, MethodReviewsResolve,
		MethodTasksSnooze, MethodTasksEndSnooze, MethodRemindersAcknowledge,
		MethodRemindersCreate, MethodRemindersUpdate, MethodRemindersDelete, MethodAlertsList,
		MethodChannelsList, MethodChannelsGet, MethodChannelsAdd, MethodChannelsSetToken, MethodChannelsUpdate,
		MethodChannelsPause, MethodChannelsResume, MethodChannelsPair, MethodChannelsUnpair, MethodChannelsTest,
		MethodChannelsRemove,
		MethodSourcesList, MethodSourcesRuns, MethodSourcesSetSchedule, MethodSourcesRefresh, MethodSourcesAdd, MethodSourcesSetToken,
		MethodSourcesMetrics, MethodSourcesMCP, MethodCollectItems, MethodTasksAssist, MethodAssistanceGet, MethodAssistanceSet,
		MethodProposalsList, MethodProposalsAccept, MethodProposalsAttach, MethodProposalsDismiss,
		MethodProposalsAssociate, MethodProposalsSeparate, MethodAnalyzeNotes,
		MethodFlowsDefine, MethodFlowsShadow, MethodFlowsActivate, MethodFlowsGet, MethodFlowsRuns, MethodFlowsSuggest,
	}
	out = append(out, CredentialMethods()...)
	return append(out, MethodStoreBackup, MethodStoreExport)
}

// Notifications returns every notification the core sends in this version,
// in a fixed order.
func Notifications() []string {
	return []string{NotifyChangesCommitted, NotifyChangesResync}
}

// Request is a JSON-RPC request. Every request carries an id; the protocol
// has no notifications from clients and no batches.
type Request struct {
	JSONRPC string `json:"jsonrpc" jsonschema:"const=2.0"`
	// ID is a string or a number, echoed in the response.
	ID     jsontext.Value `json:"id"`
	Method string         `json:"method" jsonschema:"minLength=1"`
	Params jsontext.Value `json:"params,omitzero"`
	// TimeoutMS is the request deadline in milliseconds, at most
	// [MaxTimeout]. Zero, like an absent member, means [DefaultTimeout].
	TimeoutMS int64 `json:"timeout_ms,omitzero" jsonschema:"minimum=0,maximum=10000"`
}

// Response is a JSON-RPC response. Exactly one of Result and Error is set.
type Response struct {
	JSONRPC string         `json:"jsonrpc" jsonschema:"const=2.0"`
	ID      jsontext.Value `json:"id"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
}

// Notification is a JSON-RPC notification from the core: a frame without
// an id, which the client does not answer. The core sends one only on a
// session that asked for it, such as with changes.subscribe.
type Notification struct {
	JSONRPC string         `json:"jsonrpc" jsonschema:"const=2.0"`
	Method  string         `json:"method" jsonschema:"minLength=1"`
	Params  jsontext.Value `json:"params"`
}

// Error is a JSON-RPC error object. Clients branch on Data.Code; the
// numeric code only follows the JSON-RPC convention.
type Error struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitzero"`
}

// JSON-RPC numeric error codes.
const (
	RPCParseError     = -32700
	RPCInvalidRequest = -32600
	RPCMethodNotFound = -32601
	RPCInvalidParams  = -32602
	RPCInternalError  = -32603
	// RPCCommandFailed is the code of every error a command itself
	// reports, such as a revision conflict.
	RPCCommandFailed = -32000
)

// Code is a machine-readable error code from docs/api-and-mcp.md.
type Code string

// Error codes used by this version.
const (
	CodeValidationFailed Code = "validation_failed"
	// CodeUnauthenticated refuses an MCP client whose name or token is
	// not valid, including after the token was rotated or the client was
	// revoked.
	CodeUnauthenticated Code = "unauthenticated"
	// CodeForbidden refuses a request the session's scopes do not allow.
	CodeForbidden           Code = "forbidden"
	CodeNotFound            Code = "not_found"
	CodeRevisionConflict    Code = "revision_conflict"
	CodeIdempotencyConflict Code = "idempotency_conflict"
	CodeIncompatibleVersion Code = "incompatible_version"
	// CodeCanceled is retryable: the request missed its deadline.
	CodeCanceled Code = "canceled"
	// CodeTemporarilyUnavailable is retryable; the local core answers it
	// while it drains.
	CodeTemporarilyUnavailable Code = "temporarily_unavailable"
	// CodeInternal reports a failure the server does not describe; the
	// details are in its log.
	CodeInternal Code = "internal"
	// CodeSecretUnavailable reports that the core could not keep or
	// remove a channel's secret. It is retryable when the secret store
	// failed, and not when the core runs without one. The message says
	// what took effect: after channels.add the channel exists without
	// its token.
	CodeSecretUnavailable Code = "secret_unavailable"
)

// Enum lists every code.
func (Code) Enum() []string {
	return []string{
		string(CodeValidationFailed), string(CodeUnauthenticated), string(CodeForbidden), string(CodeNotFound), string(CodeRevisionConflict),
		string(CodeIdempotencyConflict), string(CodeIncompatibleVersion), string(CodeCanceled),
		string(CodeTemporarilyUnavailable), string(CodeInternal), string(CodeSecretUnavailable),
	}
}

// ErrorData is the Taskline part of an error.
type ErrorData struct {
	Code      Code `json:"code"`
	Retryable bool `json:"retryable"`
	// RequestID matches the server's log entry for the request.
	RequestID string `json:"request_id"`
	// Fields lists the invalid fields of a validation_failed error.
	Fields []FieldError `json:"fields,omitzero"`
	// Current is the stored task of a revision_conflict error over a task,
	// CurrentGroup the stored group, CurrentOrganization the stored
	// organization, CurrentContact the stored contact and CurrentChannel
	// the stored channel of one over those.
	Current             *Task         `json:"current,omitzero"`
	CurrentGroup        *Group        `json:"current_group,omitzero"`
	CurrentOrganization *Organization `json:"current_organization,omitzero"`
	CurrentContact      *Contact      `json:"current_contact,omitzero"`
	CurrentChannel      *Channel      `json:"current_channel,omitzero"`
	// CurrentProposal is the stored proposal of a revision_conflict over
	// a proposal: its evidence changed since the caller saw it.
	CurrentProposal    *Proposal        `json:"current_proposal,omitzero"`
	CurrentContextItem *ContextItem     `json:"current_context_item,omitzero"`
	CurrentReview      *ReviewCondition `json:"current_review,omitzero"`
	// ConflictingFields lists, for a revision_conflict over a task, the
	// fields the request sets that an explicit edit changed after its
	// expected_revision; absent when none is known to have changed.
	ConflictingFields []string `json:"conflicting_fields,omitzero"`
	// Supported is the server's API range in an incompatible_version error.
	Supported *VersionRange `json:"supported,omitzero"`
}

// FieldError describes one invalid field.
type FieldError struct {
	Field   string `json:"field"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// Candidates are the instants to choose from instead, with the offset
	// of the field's zone: both occurrences of a local time a clock change
	// repeats (ambiguous_time), or the first instant after a local time it
	// skips (nonexistent_time). One whose offset has seconds, which RFC
	// 3339 cannot write, is in UTC.
	Candidates []time.Time `json:"candidates,omitzero" jsonschema:"maxItems=2"`
}

// Version is a protocol version. Minor versions add to a major version
// compatibly; a different major version is a different protocol.
type Version struct {
	Major int `json:"major" jsonschema:"minimum=0"`
	Minor int `json:"minor" jsonschema:"minimum=0"`
}

// String returns the version as major.minor.
func (v Version) String() string { return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) }

// Compare orders versions by major, then minor.
func (v Version) Compare(o Version) int {
	if v.Major != o.Major {
		return v.Major - o.Major
	}
	return v.Minor - o.Minor
}

// VersionRange is an inclusive range of versions.
type VersionRange struct {
	Min Version `json:"min"`
	Max Version `json:"max"`
}

// Supported returns the versions this build speaks.
func Supported() VersionRange {
	return VersionRange{Min: Version{Major: 1, Minor: 0}, Max: Version{Major: 1, Minor: 0}}
}

// Negotiate returns the highest version in both ranges. It reports false
// when the ranges do not overlap.
func Negotiate(a, b VersionRange) (Version, bool) {
	hi := slices.MinFunc([]Version{a.Max, b.Max}, Version.Compare)
	lo := slices.MaxFunc([]Version{a.Min, b.Min}, Version.Compare)
	if hi.Compare(lo) < 0 {
		return Version{}, false
	}
	return hi, true
}

// HelloParams opens a session. A server ignores members it does not know,
// so a later client can add one without breaking the handshake.
type HelloParams struct {
	Client ClientInfo `json:"client"`
	// API is the range of versions the client speaks.
	API VersionRange `json:"api"`
	// Credential authenticates a registered MCP client; without it the
	// session runs as the owner. A later hello on the same session must
	// present the same identity.
	Credential *Credential `json:"credential,omitzero"`
}

// ClientInfo names the client for the server's log and the audit trail.
type ClientInfo struct {
	// Name is the name the local program gives for itself: 1 to 64
	// printable code points, not only spaces, with no control or
	// invisible format character. It is self-declared and grants nothing;
	// an MCP client is identified by its credential, and audited under its
	// client ID and registered name.
	Name    string `json:"name" jsonschema:"minLength=1,maxLength=64"`
	BuildID string `json:"build_id,omitzero" jsonschema:"maxLength=128"`
}

// State is the server's lifecycle state.
type State string

// Server states.
const (
	StateRunning  State = "running"
	StateDraining State = "draining"
)

// Enum lists every state.
func (State) Enum() []string { return []string{string(StateRunning), string(StateDraining)} }

// HelloResult describes the server and the negotiated version.
type HelloResult struct {
	API       Version      `json:"api"`
	Supported VersionRange `json:"supported"`
	Server    ServerInfo   `json:"server"`
	Store     StoreInfo    `json:"store"`
	State     State        `json:"state"`
	// Actor is who the session runs as.
	Actor Actor `json:"actor"`
	// Methods lists the methods the session may call with its scopes at
	// hello.
	Methods []string `json:"methods"`
	// Features lists what the core does beyond its methods, such as
	// [FeatureNotifications] and [FeatureFeedIndex]. A client ignores a
	// feature it does not know.
	Features   []string    `json:"features"`
	Workspaces []Workspace `json:"workspaces"`
	Limits     Limits      `json:"limits"`
}

// ServerInfo identifies the running helper.
type ServerInfo struct {
	BuildID string `json:"build_id"`
	PID     int    `json:"pid" jsonschema:"minimum=1"`
}

// StoreInfo identifies the open store and the schema versions this build
// can open. The schema check is separate from the API check.
type StoreInfo struct {
	StoreID       string `json:"store_id" jsonschema:"format=uuid"`
	SchemaVersion int    `json:"schema_version" jsonschema:"minimum=1"`
	MinSchema     int    `json:"min_schema" jsonschema:"minimum=1"`
	MaxSchema     int    `json:"max_schema" jsonschema:"minimum=1"`
}

// WorkspaceKind says where a workspace lives.
type WorkspaceKind string

// WorkspaceLocal is a workspace stored by the local core.
const WorkspaceLocal WorkspaceKind = "local"

// Enum lists every kind.
func (WorkspaceKind) Enum() []string { return []string{string(WorkspaceLocal)} }

// Workspace is a workspace the client may use.
type Workspace struct {
	ID   string        `json:"id" jsonschema:"format=uuid"`
	Kind WorkspaceKind `json:"kind"`
}

// Limits tells clients the bounds the server enforces.
type Limits struct {
	MaxFrameBytes    int   `json:"max_frame_bytes"`
	PageBudgetBytes  int   `json:"page_budget_bytes"`
	DefaultTimeoutMS int64 `json:"default_timeout_ms"`
	MaxTimeoutMS     int64 `json:"max_timeout_ms"`
	// MaxNotificationChanges is the most entities one changes.committed
	// names ([MaxNotifiedChanges]).
	MaxNotificationChanges int `json:"max_notification_changes"`
}

// CurrentLimits returns the limits of this version.
func CurrentLimits() Limits {
	return Limits{
		MaxFrameBytes:    MaxFrameSize,
		PageBudgetBytes:  PageBudget,
		DefaultTimeoutMS: DefaultTimeout.Milliseconds(),
		MaxTimeoutMS:     MaxTimeout.Milliseconds(),

		MaxNotificationChanges: MaxNotifiedChanges,
	}
}

// DrainParams asks the core to replace itself with the binary at its
// launch path (docs/architecture.md §5). A server ignores members it does
// not know.
type DrainParams struct {
	// API is the range of versions the client speaks. When the core
	// refuses the drain and speaks no version in this range, it answers
	// incompatible_version with a restart instruction instead of a refusal
	// the client could not use.
	API *VersionRange `json:"api,omitzero"`
}

// DrainResult answers drain. State is draining when the core honored this
// drain or an earlier one, and the same answer repeats until it is gone;
// draining without Target means that the core is stopping and does not
// hand off. State is running when the core refused this drain; Refusal
// says why, and the client uses the running core.
type DrainResult struct {
	State State `json:"state"`
	// Target is the build ID of the binary the core hands off to.
	Target string `json:"target_build_id,omitzero" jsonschema:"maxLength=128"`
	// Refusal says why a running core refused the drain.
	Refusal *DrainRefusal `json:"refusal,omitzero"`
}

// RefusalReason says why a core refused a drain.
type RefusalReason string

// Refusal reasons.
const (
	// RefusalMaintenance: a backup or restore runs; the client drains
	// again once it ends.
	RefusalMaintenance RefusalReason = "maintenance"
	// RefusalUnchanged: the binary at the launch path is the running
	// build, so there is nothing to hand off to. A client of another
	// build, such as a development build next to an installed copy, gets
	// this answer.
	RefusalUnchanged RefusalReason = "unchanged"
	// RefusalTargetUnusable: the core does not know its launch path, or the
	// binary there is missing or cannot run, or `version --json` did not
	// describe it within 2 s and 16 KiB, or reported another build than its
	// file has.
	RefusalTargetUnusable RefusalReason = "target_unusable"
	// RefusalSchemaUnsupported: the binary at the launch path cannot open
	// the store's current schema version.
	RefusalSchemaUnsupported RefusalReason = "schema_unsupported"
)

// Enum lists every reason.
func (RefusalReason) Enum() []string {
	return []string{
		string(RefusalMaintenance), string(RefusalUnchanged), string(RefusalTargetUnusable), string(RefusalSchemaUnsupported),
	}
}

// DrainRefusal says why a core refused a drain.
type DrainRefusal struct {
	Reason RefusalReason `json:"reason"`
	// Message describes the refusal for a person.
	Message string `json:"message"`
}

// SchemaRange is the range of store schema versions a build can open.
type SchemaRange struct {
	MinSchema int `json:"min_schema" jsonschema:"minimum=1"`
	MaxSchema int `json:"max_schema" jsonschema:"minimum=1"`
}

// VersionReport is the output of `taskline version --json`. A core runs
// the binary at its launch path with these arguments before it hands off,
// and hands off only when the report shows that the binary can open the
// store's schema version. Readers ignore members they do not know, so a
// later build can add one.
type VersionReport struct {
	// BuildID is the SHA-256 of the executable file, with the prefix
	// "sha256:".
	BuildID string `json:"build_id" jsonschema:"maxLength=128"`
	// Version is the module version of the build, or "(devel)".
	Version string `json:"version"`
	// API is the range of protocol versions the build speaks.
	API VersionRange `json:"api"`
	// Store is the range of store schema versions the build can open; the
	// newest is its migration head.
	Store SchemaRange `json:"store"`
}
