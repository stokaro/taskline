package ipc

import (
	"log/slog"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// The channels methods manage the notification channels of a workspace
// (docs/notifications.md). The owner calls them, and an MCP client with
// the admin scope; a client with read or write gets forbidden.
const (
	MethodChannelsList = "channels.list"
	MethodChannelsGet  = "channels.get"
	// The add method creates a channel and stores its provider token in
	// the core's secret store; set_token replaces the token.
	MethodChannelsAdd      = "channels.add"
	MethodChannelsSetToken = "channels.set_token"
	MethodChannelsUpdate   = "channels.update"
	MethodChannelsPause    = "channels.pause"
	MethodChannelsResume   = "channels.resume"
	// The pair method opens a pairing challenge and answers with its
	// code, once; unpair forgets the peer or the open challenge.
	MethodChannelsPair   = "channels.pair"
	MethodChannelsUnpair = "channels.unpair"
	// The test method asks the provider whom the stored token belongs to.
	// It sends no message.
	MethodChannelsTest   = "channels.test"
	MethodChannelsRemove = "channels.remove"
)

// ChannelMethods returns the channels methods in the order of [Methods].
func ChannelMethods() []string {
	return []string{
		MethodChannelsList, MethodChannelsGet, MethodChannelsAdd, MethodChannelsSetToken, MethodChannelsUpdate,
		MethodChannelsPause, MethodChannelsResume, MethodChannelsPair, MethodChannelsUnpair, MethodChannelsTest,
		MethodChannelsRemove,
	}
}

// MaxTokenLength is the longest provider token in bytes, which is what a
// secret store keeps.
const MaxTokenLength = 16 << 10

// Token is the provider token of a channel in a request. No result
// carries one. Its text forms hide the value, so a token that reaches a
// log or an error message by mistake does so as a placeholder; JSON
// carries the value, which is how a client sends it.
type Token string

// tokenPlaceholder stands for a token in text.
const tokenPlaceholder = "[token]"

// String hides the token.
func (Token) String() string { return tokenPlaceholder }

// GoString hides the token under %#v.
func (Token) GoString() string { return tokenPlaceholder }

// LogValue hides the token in a log attribute.
func (Token) LogValue() slog.Value { return slog.StringValue(tokenPlaceholder) }

// Reveal returns the token itself, for the secret store.
func (t Token) Reveal() string { return string(t) }

// ChannelKind is the kind of a channel, which selects its adapter.
type ChannelKind string

// Enum lists the channel kinds of the domain.
func (ChannelKind) Enum() []string { return names(domain.ChannelKinds()) }

// ChannelDirection says whether a channel sends, takes updates or both.
type ChannelDirection string

// Enum lists the directions of the domain.
func (ChannelDirection) Enum() []string { return names(domain.ChannelDirections()) }

// DigestCadence is an opt-in delivery schedule for changes.
type DigestCadence string

// Enum lists supported digest intervals.
func (DigestCadence) Enum() []string { return names(domain.DigestCadences()) }

// ContentLevel is how much of a task a channel's message shows.
type ContentLevel string

// Enum lists the content levels of the domain.
func (ContentLevel) Enum() []string { return names(domain.ContentLevels()) }

// AudienceKind is the kind of a channel's organization policy.
type AudienceKind string

// Enum lists the audience kinds of the domain.
func (AudienceKind) Enum() []string { return names(domain.AudienceKinds()) }

// PairingStatus is the state of a channel's pairing.
type PairingStatus string

// Enum lists the pairing states of the domain.
func (PairingStatus) Enum() []string { return names(domain.PairingStatuses()) }

// ChannelFault classifies the failure of a channel's call.
type ChannelFault string

// Enum lists the faults of the domain.
func (ChannelFault) Enum() []string { return names(domain.ChannelFaults()) }

// UpdateRefusal is why a channel refused an update.
type UpdateRefusal string

// Enum lists the refusal reasons of the domain.
func (UpdateRefusal) Enum() []string { return names(domain.UpdateRefusals()) }

// QuietHours is the daily window in which a channel holds its
// notifications, as reads carry it: from Start up to, not including,
// End, each written HH:MM on a 24-hour clock in the channel's time zone.
// A start after the end runs over midnight.
type QuietHours struct {
	Start string `json:"start" jsonschema:"minLength=5,maxLength=5"`
	End   string `json:"end" jsonschema:"minLength=5,maxLength=5"`
}

// QuietHoursSpec is the quiet hours a client sets, as [QuietHours].
type QuietHoursSpec struct {
	Start string `json:"start" jsonschema:"minLength=5,maxLength=5"`
	End   string `json:"end" jsonschema:"minLength=5,maxLength=5"`
}

// ChannelAudience is the organization policy of a channel as reads carry
// it: whose tasks leave through it, and whose a task captured through it
// is (docs/security-and-policy.md §1).
type ChannelAudience struct {
	Kind AudienceKind `json:"kind"`
	// Personal says, for the kind organizations, that personal tasks
	// leave too.
	Personal bool `json:"personal,omitzero"`
	// Organizations are the organizations the channel names, in ID
	// order: one or more for the kind organizations, one for bound and
	// none for personal.
	Organizations []string `json:"organizations" jsonschema:"maxItems=50"`
}

// AudienceSpec is the audience a client sets, as [ChannelAudience].
type AudienceSpec struct {
	Kind          AudienceKind `json:"kind"`
	Personal      bool         `json:"personal,omitzero"`
	Organizations []string     `json:"organizations,omitzero" jsonschema:"maxItems=50"`
}

// ChannelPairing is the pairing of a channel. It never carries the
// pairing code or its hash.
type ChannelPairing struct {
	Status PairingStatus `json:"status"`
	// Conversation and Sender name the peer of a paired channel as its
	// provider does, such as a Telegram chat ID and user ID.
	Conversation string    `json:"conversation,omitzero" jsonschema:"maxLength=128"`
	Sender       string    `json:"sender,omitzero" jsonschema:"maxLength=128"`
	PairedAt     time.Time `json:"paired_at,omitzero"`
	// ExpiresAt is when the open challenge of a pending pairing ends.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// Generation counts the changes of the pairing, from 0 for a channel
	// that was never paired.
	Generation int64 `json:"generation" jsonschema:"minimum=0"`
}

// ChannelHealth is what the last calls of one direction of a channel
// did.
type ChannelHealth struct {
	LastOKAt    time.Time `json:"last_ok_at,omitzero"`
	LastFaultAt time.Time `json:"last_fault_at,omitzero"`
	// Fault is the fault of the last failed call since the last success;
	// absent when the last call succeeded or none was made.
	Fault ChannelFault `json:"fault,omitzero"`
	// Failures counts the failed calls since the last success.
	Failures int `json:"failures" jsonschema:"minimum=0"`
	// RetryAt is the earliest time of the next call after a fault.
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// ChannelRefusal counts the updates a channel refused for one reason.
type ChannelRefusal struct {
	Reason  UpdateRefusal `json:"reason"`
	Count   int           `json:"count" jsonschema:"minimum=1"`
	FirstAt time.Time     `json:"first_at"`
	LastAt  time.Time     `json:"last_at"`
}

// Channel is a notification channel as reads and results carry it: its
// settings, at a revision, and what it learned while it ran, which has
// none. It never carries a secret: the provider token and the reference
// key stay in the core's secret store, and the pairing code is shown
// once, by channels.pair.
type Channel struct {
	ID          string           `json:"id" jsonschema:"format=uuid"`
	WorkspaceID string           `json:"workspace_id" jsonschema:"format=uuid"`
	Revision    int64            `json:"revision" jsonschema:"minimum=1"`
	Name        string           `json:"name" jsonschema:"minLength=1,maxLength=64"`
	Kind        ChannelKind      `json:"kind"`
	Direction   ChannelDirection `json:"direction"`
	// Paused is the owner's manual stop: a paused channel neither sends
	// nor takes updates, whatever its health.
	Paused       bool         `json:"paused"`
	ContentLevel ContentLevel `json:"content_level"`
	// MinUrgency is the least urgency of a task whose reminders the
	// channel carries.
	Digest     DigestCadence `json:"digest_cadence,omitzero"`
	MinUrgency Urgency       `json:"min_urgency"`
	// GraceSeconds is how long the channel waits after an alert before it
	// sends, so the native alert comes first.
	GraceSeconds int64 `json:"grace_seconds" jsonschema:"minimum=0,maximum=86400"`
	// QuietHours is absent for a channel without quiet hours.
	QuietHours *QuietHours `json:"quiet_hours,omitzero"`
	// TimeZone is the IANA zone of the quiet hours and of the snooze
	// choices a message offers; absent when the channel has none.
	TimeZone  string          `json:"time_zone,omitzero" jsonschema:"maxLength=64"`
	Audience  ChannelAudience `json:"audience"`
	OwnerID   string          `json:"owner_id" jsonschema:"format=uuid"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by" jsonschema:"format=uuid"`

	Pairing ChannelPairing `json:"pairing"`
	// UpdateOffset is the provider's ID of the last update the channel
	// took, or 0 before the first.
	UpdateOffset int64 `json:"update_offset" jsonschema:"minimum=0"`
	// Receive and Send are the health of taking updates and of sending.
	Receive ChannelHealth `json:"receive"`
	Send    ChannelHealth `json:"send"`
	// Refusals count the updates the channel refused, by reason, in the
	// channels of channels.list and channels.get; a command result leaves
	// the member out.
	Refusals []ChannelRefusal `json:"refusals,omitzero" jsonschema:"maxItems=16"`
}

// ListChannelsParams asks for the channels of a workspace.
type ListChannelsParams struct {
	AfterID     string `json:"after_id,omitzero" jsonschema:"format=uuid"`
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// ListChannelsResult lists a bounded page by name, with the last ID as continuation.
type ListChannelsResult struct {
	Channels []Channel `json:"channels" jsonschema:"maxItems=20"`
	NextID   string    `json:"next_id,omitzero" jsonschema:"format=uuid"`
}

// ChannelParams names a channel for channels.get and channels.pair.
type ChannelParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	ID          string `json:"id" jsonschema:"format=uuid"`
}

// TestChannelParams checks the token, or sends one synthetic ping when
// Deliver is true. A ping uses the displayed revision and pairing generation.
type TestChannelParams struct {
	ChannelParams
	Deliver           bool  `json:"deliver,omitzero"`
	ExpectedRevision  int64 `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	PairingGeneration int64 `json:"pairing_generation,omitzero" jsonschema:"minimum=0"`
}

// AddChannelParams creates a channel and stores its token. A setting left
// out takes its default: both directions, the title, urgent tasks, a
// grace of five minutes, no quiet hours and a personal audience.
type AddChannelParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	// ID is the client-chosen channel ID; the server generates one when
	// it is absent.
	ID           string           `json:"id,omitzero" jsonschema:"format=uuid"`
	Name         string           `json:"name" jsonschema:"minLength=1,maxLength=64"`
	Kind         ChannelKind      `json:"kind"`
	Direction    ChannelDirection `json:"direction,omitzero"`
	ContentLevel ContentLevel     `json:"content_level,omitzero"`
	Digest       DigestCadence    `json:"digest_cadence,omitzero"`
	MinUrgency   Urgency          `json:"min_urgency,omitzero"`
	GraceSeconds *int64           `json:"grace_seconds,omitzero" jsonschema:"minimum=0,maximum=86400"`
	QuietHours   *QuietHoursSpec  `json:"quiet_hours,omitzero"`
	// TimeZone is required with quiet hours.
	TimeZone string        `json:"time_zone,omitzero" jsonschema:"minLength=1,maxLength=64"`
	Audience *AudienceSpec `json:"audience,omitzero"`
	// Token is the provider token. The core stores it in its secret store
	// under the channel's ID and keeps it out of the receipt, the audit
	// record and its log. A retry with the same idempotency key stores it
	// again.
	Token Token `json:"token" jsonschema:"minLength=1,maxLength=16384"`
}

// SetChannelTokenParams replaces the provider token of a channel.
type SetChannelTokenParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	ID          string `json:"id" jsonschema:"format=uuid"`
	Token       Token  `json:"token" jsonschema:"minLength=1,maxLength=16384"`
}

// SetChannelTokenResult answers channels.set_token with the channel
// whose token was stored.
type SetChannelTokenResult struct {
	Channel Channel `json:"channel"`
}

// ChangeChannelParams names a channel at the revision the client last
// saw. The methods channels.pause, channels.resume, channels.unpair and
// channels.remove take it.
type ChangeChannelParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string `json:"id" jsonschema:"format=uuid"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=1"`
}

// UpdateChannelParams changes the settings of a channel. An absent
// member keeps its setting. Null removes the quiet hours or the time
// zone, which a channel with quiet hours keeps; null for any other
// member fails with reason required. The embedded members are inlined.
type UpdateChannelParams struct {
	ChangeChannelParams

	Name         Patch[string]           `json:"name,omitzero" jsonschema:"minLength=1,maxLength=64"`
	Direction    Patch[ChannelDirection] `json:"direction,omitzero"`
	ContentLevel Patch[ContentLevel]     `json:"content_level,omitzero"`
	Digest       Patch[DigestCadence]    `json:"digest_cadence,omitzero"`
	MinUrgency   Patch[Urgency]          `json:"min_urgency,omitzero"`
	GraceSeconds Patch[int64]            `json:"grace_seconds,omitzero" jsonschema:"minimum=0,maximum=86400"`
	QuietHours   Patch[QuietHoursSpec]   `json:"quiet_hours,omitzero"`
	TimeZone     Patch[string]           `json:"time_zone,omitzero" jsonschema:"minLength=1,maxLength=64"`
	Audience     Patch[AudienceSpec]     `json:"audience,omitzero"`
}

// PairChannelResult answers channels.pair: the open challenge. Code is
// the pairing code to pass to the channel's peer. This answer is the only
// place it appears: the core keeps its hash, and a repeated call opens a
// new challenge with another code.
type PairChannelResult struct {
	Channel   Channel   `json:"channel"`
	Code      string    `json:"code" jsonschema:"minLength=1,maxLength=64"`
	ExpiresAt time.Time `json:"expires_at"`
	CommitSeq int64     `json:"commit_seq" jsonschema:"minimum=0"`
}

// ChannelIdentity is whom a provider says a token belongs to, such as a
// Telegram bot: its ID, its display name and its handle.
type ChannelIdentity struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitzero"`
	Handle string `json:"handle,omitzero"`
}

// TestChannelResult answers channels.test. OK says that the provider
// accepted the stored token, and Identity is then whom it belongs to;
// otherwise Fault classifies the failure, a missing token included, and
// Status is the provider's status code when it gave one. For a ping, Sent
// denotes confirmed delivery. Refusal reports a local routing decision,
// and Uncertain reports an ambiguous provider response.
type TestChannelResult struct {
	OK        bool             `json:"ok"`
	Sent      bool             `json:"sent,omitzero"`
	Refusal   string           `json:"refusal,omitzero"`
	Uncertain bool             `json:"uncertain,omitzero"`
	Identity  *ChannelIdentity `json:"identity,omitzero"`
	Fault     ChannelFault     `json:"fault,omitzero"`
	Status    int              `json:"status,omitzero"`
}

// ChannelOf renders a channel as a command left it. The refused updates
// are left out unless the entity carries some; [ChannelReadOf] renders a
// channel that a query returned.
func ChannelOf(e application.ChannelEntity) Channel {
	r := e.Channel.Record()
	out := Channel{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), Name: r.Name.String(),
		Kind: ChannelKind(r.Kind), Direction: ChannelDirection(r.Direction), Paused: r.Paused,
		Digest:       DigestCadence(r.Digest),
		ContentLevel: ContentLevel(r.Content), MinUrgency: Urgency(r.MinUrgency), GraceSeconds: int64(r.Grace / time.Second),
		TimeZone: r.TimeZone, Audience: audienceOf(r.Audience), OwnerID: r.Owner.String(),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
		Pairing: pairingOf(e.State.Pairing), UpdateOffset: e.State.Offset,
		Receive: healthOf(e.State.Receive), Send: healthOf(e.State.Send),
	}
	if !r.Quiet.IsZero() {
		out.QuietHours = &QuietHours{Start: r.Quiet.Start.String(), End: r.Quiet.End.String()}
	}
	for _, c := range e.Refusals {
		out.Refusals = append(out.Refusals, ChannelRefusal{Reason: UpdateRefusal(c.Reason), Count: c.Count, FirstAt: c.FirstAt, LastAt: c.LastAt})
	}
	return out
}

// ChannelReadOf renders a channel that a query returned: its refusals
// are a list, empty when it refused nothing.
func ChannelReadOf(e application.ChannelEntity) Channel {
	out := ChannelOf(e)
	if out.Refusals == nil {
		out.Refusals = []ChannelRefusal{}
	}
	return out
}

func audienceOf(a domain.ChannelAudience) ChannelAudience {
	out := ChannelAudience{Kind: AudienceKind(a.Kind), Personal: a.Personal, Organizations: make([]string, 0, len(a.Organizations))}
	for _, id := range a.Organizations {
		out.Organizations = append(out.Organizations, id.String())
	}
	return out
}

// pairingOf renders a pairing without its code hash.
func pairingOf(p domain.ChannelPairing) ChannelPairing {
	return ChannelPairing{
		Status: PairingStatus(p.Status), Conversation: p.Peer.Conversation, Sender: p.Peer.Sender, PairedAt: p.PairedAt,
		ExpiresAt: p.ExpiresAt, Generation: p.Generation,
	}
}

func healthOf(h domain.ChannelHealth) ChannelHealth {
	return ChannelHealth{
		LastOKAt: h.LastOKAt, LastFaultAt: h.LastFaultAt, Fault: ChannelFault(h.Fault), Failures: h.Failures, RetryAt: h.RetryAt,
	}
}
