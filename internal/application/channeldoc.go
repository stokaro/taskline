package application

import (
	"encoding/json/v2"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// channelDoc is the stored form of a channel in a receipt result. Like
// [taskDoc] it is independent of the wire format; members added later are
// omitted when zero. It holds the settings and the pairing as the command
// left them, without the hash of an open challenge, and neither the
// offset, the lease nor the health, which a replay does not need: a
// caller reads the channel for those.
type channelDoc struct {
	ID               string    `json:"id"`
	WorkspaceID      string    `json:"workspace_id"`
	Revision         int64     `json:"revision"`
	Name             string    `json:"name"`
	Kind             string    `json:"kind"`
	Direction        string    `json:"direction"`
	Paused           bool      `json:"paused,omitzero"`
	ContentLevel     string    `json:"content_level"`
	Digest           string    `json:"digest_cadence,omitzero"`
	MinUrgency       string    `json:"min_urgency"`
	GraceSeconds     int64     `json:"grace_seconds,omitzero"`
	QuietStart       *int      `json:"quiet_start,omitzero"`
	QuietEnd         *int      `json:"quiet_end,omitzero"`
	TimeZone         string    `json:"time_zone,omitzero"`
	Audience         string    `json:"audience"`
	AudiencePersonal bool      `json:"audience_personal,omitzero"`
	Organizations    []string  `json:"organizations,omitzero"`
	Owner            string    `json:"owner_id"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	UpdatedBy        string    `json:"updated_by"`

	PairingStatus     string    `json:"pairing_status"`
	PairingExpiresAt  time.Time `json:"pairing_expires_at,omitzero"`
	PeerConversation  string    `json:"peer_conversation,omitzero"`
	PeerSender        string    `json:"peer_sender,omitzero"`
	PairedAt          time.Time `json:"paired_at,omitzero"`
	PairingGeneration int64     `json:"pairing_generation,omitzero"`
}

func encodeChannel(e ChannelEntity) ([]byte, error) {
	r, p := e.Channel.Record(), e.State.Pairing
	d := channelDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), Name: r.Name.String(),
		Kind: string(r.Kind), Direction: string(r.Direction), Paused: r.Paused, ContentLevel: string(r.Content),
		Digest: string(r.Digest), MinUrgency: string(r.MinUrgency), GraceSeconds: int64(r.Grace / time.Second), TimeZone: r.TimeZone,
		Audience: string(r.Audience.Kind), AudiencePersonal: r.Audience.Personal, Owner: r.Owner.String(),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
		PairingStatus: string(p.Status), PairingExpiresAt: p.ExpiresAt, PeerConversation: p.Peer.Conversation,
		PeerSender: p.Peer.Sender, PairedAt: p.PairedAt, PairingGeneration: p.Generation,
	}
	if !r.Quiet.IsZero() {
		start, end := int(r.Quiet.Start), int(r.Quiet.End)
		d.QuietStart, d.QuietEnd = &start, &end
	}
	for _, id := range r.Audience.Organizations {
		d.Organizations = append(d.Organizations, id.String())
	}
	return encodeDoc(d)
}

// decodeChannelEntity restores the channel stored in a receipt result. As
// for a task, any failure means the stored result is corrupt, so the error
// carries only [domain.ErrCorruptRecord].
func decodeChannelEntity(b []byte) (Entity, error) {
	e, err := restoreChannelDoc(b)
	if err != nil {
		return nil, errCorruptResult(err)
	}
	return e, nil
}

func restoreChannelDoc(b []byte) (ChannelEntity, error) {
	var d channelDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return ChannelEntity{}, err
	}
	r := domain.ChannelRecord{
		Revision: domain.Revision(d.Revision), Kind: domain.ChannelKind(d.Kind), Direction: domain.ChannelDirection(d.Direction),
		Paused: d.Paused, Content: domain.ContentLevel(d.ContentLevel), MinUrgency: domain.Urgency(d.MinUrgency),
		Digest: domain.DigestCadence(d.Digest),
		Grace:  time.Duration(d.GraceSeconds) * time.Second, TimeZone: d.TimeZone,
		Audience:  domain.ChannelAudience{Kind: domain.AudienceKind(d.Audience), Personal: d.AudiencePersonal},
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	if d.QuietStart != nil && d.QuietEnd != nil {
		r.Quiet = domain.QuietHours{Start: domain.DayMinute(*d.QuietStart), End: domain.DayMinute(*d.QuietEnd)}
	}
	var err error
	if r.ID, err = domain.ParseChannelID(d.ID); err != nil {
		return ChannelEntity{}, errx.Wrap("id", err)
	}
	if r.WorkspaceID, err = domain.ParseWorkspaceID(d.WorkspaceID); err != nil {
		return ChannelEntity{}, errx.Wrap("workspace_id", err)
	}
	if r.Name, err = domain.ParseChannelName(d.Name); err != nil {
		return ChannelEntity{}, errx.Wrap("name", err)
	}
	if r.Owner, err = domain.ParsePrincipalID(d.Owner); err != nil {
		return ChannelEntity{}, errx.Wrap("owner_id", err)
	}
	if r.UpdatedBy, err = domain.ParsePrincipalID(d.UpdatedBy); err != nil {
		return ChannelEntity{}, errx.Wrap("updated_by", err)
	}
	for _, s := range d.Organizations {
		id, orgErr := domain.ParseOrganizationID(s)
		if orgErr != nil {
			return ChannelEntity{}, errx.Wrap("organizations", orgErr)
		}
		r.Audience.Organizations = append(r.Audience.Organizations, id)
	}
	c, err := domain.RestoreChannel(r)
	if err != nil {
		return ChannelEntity{}, err
	}
	state := domain.NewChannelState()
	state.Pairing = domain.ChannelPairing{
		Status: domain.PairingStatus(d.PairingStatus), ExpiresAt: d.PairingExpiresAt, PairedAt: d.PairedAt,
		Peer: domain.ChannelPeer{Conversation: d.PeerConversation, Sender: d.PeerSender}, Generation: d.PairingGeneration,
	}
	return ChannelEntity{Channel: c, State: state}, nil
}
