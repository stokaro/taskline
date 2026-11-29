package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// channelColumns are the settings of a channel, then its state, as
// scanChannel reads them from channelFrom.
const (
	channelColumns = `c.id, c.workspace_id, c.revision, c.name, c.kind, c.direction, c.paused, c.content_level, c.min_urgency,
       c.grace_seconds, c.quiet_start, c.quiet_end, c.time_zone, c.audience, c.audience_personal, c.owner_id, c.created_at,
       c.updated_at, c.updated_by, ` + channelStateColumns
	channelStateColumns = `s.pairing_status, s.pairing_code_hash, s.pairing_expires_at, s.peer_conversation, s.peer_sender,
       s.paired_at, s.pairing_generation, s.update_offset, s.lease_owner, s.lease_until,
       s.receive_ok_at, s.receive_fault_at, s.receive_fault, s.receive_failures, s.receive_retry_at,
       s.send_ok_at, s.send_fault_at, s.send_fault, s.send_failures, s.send_retry_at`
	channelFrom = ` FROM channels c JOIN channel_states s ON s.workspace_id = c.workspace_id AND s.channel_id = c.id`
)

func (t txn) Channel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID) (application.StoredChannel, error) {
	row, err := scanChannel(t.tx.QueryRowContext(ctx,
		`SELECT `+channelColumns+channelFrom+` WHERE c.workspace_id = ? AND c.id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.StoredChannel{}, errx.Classify(errors.New("the channel "+id.String()+" does not exist"), application.ErrNotFound)
	}
	if err != nil {
		return application.StoredChannel{}, err
	}
	orgs, err := queryAll(ctx, t.tx, "read the organizations of a channel", scanString,
		`SELECT organization_id FROM channel_organizations WHERE workspace_id = ? AND channel_id = ? ORDER BY organization_id`,
		ws.String(), id.String())
	if err != nil {
		return application.StoredChannel{}, err
	}
	return row.restore(orgs)
}

func (t txn) Channels(ctx context.Context, ws domain.WorkspaceID) ([]application.StoredChannel, error) {
	rows, err := queryAll(ctx, t.tx, "list channels", scanChannel,
		`SELECT `+channelColumns+channelFrom+` WHERE c.workspace_id = ? ORDER BY c.name`, ws.String())
	if err != nil {
		return nil, err
	}
	type named struct{ channel, organization string }
	pairs, err := queryAll(ctx, t.tx, "list the organizations of channels", func(row scanner) (named, error) {
		var n named
		return n, row.Scan(&n.channel, &n.organization)
	}, `SELECT channel_id, organization_id FROM channel_organizations WHERE workspace_id = ? ORDER BY channel_id, organization_id`,
		ws.String())
	if err != nil {
		return nil, err
	}
	orgs := map[string][]string{}
	for _, p := range pairs {
		orgs[p.channel] = append(orgs[p.channel], p.organization)
	}
	out := make([]application.StoredChannel, 0, len(rows))
	for i := range rows {
		c, err := rows[i].restore(orgs[rows[i].id])
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (t txn) InsertChannel(ctx context.Context, c domain.Channel) error {
	r := c.Record()
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO channels (id, workspace_id, revision, name, kind, direction, paused, content_level, min_urgency,
		        grace_seconds, quiet_start, quiet_end, time_zone, audience, audience_personal, owner_id, created_at, updated_at,
		        updated_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		append([]any{r.ID.String(), r.WorkspaceID.String()}, channelArgs(r)...)...)
	if err != nil {
		return insertError("insert channel "+r.ID.String(), err)
	}
	if orgErr := t.saveChannelOrganizations(ctx, r); orgErr != nil {
		return orgErr
	}
	_, err = t.tx.ExecContext(ctx,
		`INSERT INTO channel_states (workspace_id, channel_id, pairing_status, pairing_generation, update_offset, receive_failures,
		        send_failures)
		 VALUES (?, ?, ?, 0, 0, 0, 0)`, r.WorkspaceID.String(), r.ID.String(), string(domain.PairingNone))
	return errx.Wrap("insert the state of channel "+r.ID.String(), err)
}

// channelArgs are the settings of a channel after its ID and workspace, in
// the order of the insert; the update binds the same values.
func channelArgs(r domain.ChannelRecord) []any {
	var quietStart, quietEnd sql.NullInt64
	if !r.Quiet.IsZero() {
		quietStart, quietEnd = sql.NullInt64{Int64: int64(r.Quiet.Start), Valid: true}, sql.NullInt64{Int64: int64(r.Quiet.End), Valid: true}
	}
	return []any{
		int64(r.Revision), r.Name.String(), string(r.Kind), string(r.Direction), r.Paused, string(r.Content), string(r.MinUrgency),
		int64(r.Grace / time.Second), quietStart, quietEnd, nullable(r.TimeZone), string(r.Audience.Kind), r.Audience.Personal,
		r.Owner.String(), formatTime(r.CreatedAt), formatTime(r.UpdatedAt), r.UpdatedBy.String(),
	}
}

func (t txn) UpdateChannel(ctx context.Context, c domain.Channel, expected domain.Revision) error {
	r := c.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE channels SET revision = ?, name = ?, kind = ?, direction = ?, paused = ?, content_level = ?, min_urgency = ?,
		        grace_seconds = ?, quiet_start = ?, quiet_end = ?, time_zone = ?, audience = ?, audience_personal = ?, owner_id = ?,
		        created_at = ?, updated_at = ?, updated_by = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		append(channelArgs(r), r.WorkspaceID.String(), r.ID.String(), int64(expected))...)
	if isUniqueViolation(err) {
		return insertError("update channel "+r.ID.String(), err)
	}
	if conflict := updated("channel "+r.ID.String(), expected, res, err); conflict != nil {
		return conflict
	}
	return t.saveChannelOrganizations(ctx, r)
}

// saveChannelOrganizations replaces the organizations the channel's
// audience names.
func (t txn) saveChannelOrganizations(ctx context.Context, r domain.ChannelRecord) error {
	ws, id := r.WorkspaceID.String(), r.ID.String()
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM channel_organizations WHERE workspace_id = ? AND channel_id = ?`, ws, id); err != nil {
		return errx.Wrap("replace the organizations of channel "+id, err)
	}
	for _, org := range r.Audience.Organizations {
		_, err := t.tx.ExecContext(ctx,
			`INSERT INTO channel_organizations (workspace_id, channel_id, organization_id) VALUES (?, ?, ?)`, ws, id, org.String())
		if err != nil {
			return errx.Wrap("store the organizations of channel "+id, err)
		}
	}
	return nil
}

func (t txn) SaveChannelState(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, s domain.ChannelState) error {
	p := s.Pairing
	res, err := t.tx.ExecContext(ctx,
		`UPDATE channel_states SET pairing_status = ?, pairing_code_hash = ?, pairing_expires_at = ?, peer_conversation = ?,
		        peer_sender = ?, paired_at = ?, pairing_generation = ?, update_offset = ?, lease_owner = ?, lease_until = ?,
		        receive_ok_at = ?, receive_fault_at = ?, receive_fault = ?, receive_failures = ?, receive_retry_at = ?,
		        send_ok_at = ?, send_fault_at = ?, send_fault = ?, send_failures = ?, send_retry_at = ?
		  WHERE workspace_id = ? AND channel_id = ?`,
		append(append(append([]any{
			string(p.Status), nullableHash(p.CodeHash), nullableTime(p.ExpiresAt), nullable(p.Peer.Conversation),
			nullable(p.Peer.Sender), nullableTime(p.PairedAt), p.Generation, s.Offset, nullable(s.Lease.Owner),
			nullableTime(s.Lease.Until),
		}, healthArgs(s.Receive)...), healthArgs(s.Send)...), ws.String(), id.String())...)
	if err != nil {
		return errx.Wrap("save the state of channel "+id.String(), err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errx.Classify(errors.New("the channel "+id.String()+" does not exist"), application.ErrNotFound)
	}
	return nil
}

func nullableHash(h domain.PairingCodeHash) sql.NullString {
	if h.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: h.String(), Valid: true}
}

func healthArgs(h domain.ChannelHealth) []any {
	return []any{nullableTime(h.LastOKAt), nullableTime(h.LastFaultAt), nullable(string(h.Fault)), h.Failures, nullableTime(h.RetryAt)}
}

func (t txn) DeleteChannel(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, expected domain.Revision) error {
	for _, query := range []string{
		`DELETE FROM channel_deliveries WHERE workspace_id = ? AND channel_id = ?`,
		`DELETE FROM channel_refusals WHERE workspace_id = ? AND channel_id = ?`,
		`DELETE FROM channel_states WHERE workspace_id = ? AND channel_id = ?`,
		`DELETE FROM channel_organizations WHERE workspace_id = ? AND channel_id = ?`,
	} {
		if _, err := t.tx.ExecContext(ctx, query, ws.String(), id.String()); err != nil {
			return errx.Wrap("delete channel "+id.String(), err)
		}
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM channels WHERE workspace_id = ? AND id = ? AND revision = ?`,
		ws.String(), id.String(), int64(expected))
	if err != nil {
		return errx.Wrap("delete channel "+id.String(), err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errx.Classify(errors.New("channel "+id.String()+" is not at revision "+expected.String()), application.ErrRevisionConflict)
	}
	return nil
}

func (t txn) CountChannelRefusal(
	ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID, reason domain.UpdateRefusal, at time.Time,
) error {
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO channel_refusals (workspace_id, channel_id, reason, count, first_at, last_at) VALUES (?, ?, ?, 1, ?, ?)
		 ON CONFLICT (workspace_id, channel_id, reason) DO UPDATE SET count = count + 1, last_at = max(last_at, excluded.last_at)`,
		ws.String(), id.String(), string(reason), formatTime(at), formatTime(at))
	return errx.Wrap("count a refused update of channel "+id.String(), err)
}

func (t txn) ChannelRefusals(ctx context.Context, ws domain.WorkspaceID, id domain.ChannelID) ([]application.RefusalCount, error) {
	return queryAll(ctx, t.tx, "read the refused updates of a channel", scanRefusal,
		`SELECT reason, count, first_at, last_at FROM channel_refusals WHERE workspace_id = ? AND channel_id = ? ORDER BY reason`,
		ws.String(), id.String())
}

func scanRefusal(row scanner) (application.RefusalCount, error) {
	var (
		out                 application.RefusalCount
		reason, first, last string
	)
	if err := row.Scan(&reason, &out.Count, &first, &last); err != nil {
		return application.RefusalCount{}, errx.Wrap("read the refused updates of a channel", err)
	}
	out.Reason = domain.UpdateRefusal(reason)
	var firstErr, lastErr error
	out.FirstAt, firstErr = parseTime(first)
	out.LastAt, lastErr = parseTime(last)
	if err := errors.Join(firstErr, lastErr); err != nil {
		return application.RefusalCount{}, corrupt("read the refused updates of a channel", err)
	}
	return out, nil
}

// storedHealth is the health columns of one direction of a channel.
type storedHealth struct {
	okAt, faultAt, fault, retryAt sql.NullString
	failures                      int
}

func (h storedHealth) restore() (domain.ChannelHealth, error) {
	out := domain.ChannelHealth{Fault: domain.ChannelFault(h.fault.String), Failures: h.failures}
	var errs [3]error
	out.LastOKAt, errs[0] = parseOptionalTime(h.okAt)
	out.LastFaultAt, errs[1] = parseOptionalTime(h.faultAt)
	out.RetryAt, errs[2] = parseOptionalTime(h.retryAt)
	return out, errors.Join(errs[:]...)
}

// parseOptionalTime parses a stored time that may be NULL, which is the
// zero time.
func parseOptionalTime(s sql.NullString) (time.Time, error) {
	if !s.Valid {
		return time.Time{}, nil
	}
	return parseTime(s.String)
}

// channelRow is a channel as its row and the row of its state hold it,
// before its organizations are known.
type channelRow struct {
	id, ws, name, kind, direction, content, urgency, audience, owner, createdAt, updatedAt, updatedBy string
	revision, grace                                                                                   int64
	paused, audiencePersonal                                                                          bool
	quietStart, quietEnd                                                                              sql.NullInt64
	zone                                                                                              sql.NullString

	status                                                          string
	codeHash, expiresAt, conversation, sender, pairedAt, leaseOwner sql.NullString
	leaseUntil                                                      sql.NullString
	generation, offset                                              int64
	receive, send                                                   storedHealth
}

func scanChannel(row scanner) (channelRow, error) {
	var r channelRow
	err := row.Scan(&r.id, &r.ws, &r.revision, &r.name, &r.kind, &r.direction, &r.paused, &r.content, &r.urgency, &r.grace,
		&r.quietStart, &r.quietEnd, &r.zone, &r.audience, &r.audiencePersonal, &r.owner, &r.createdAt, &r.updatedAt, &r.updatedBy,
		&r.status, &r.codeHash, &r.expiresAt, &r.conversation, &r.sender, &r.pairedAt, &r.generation, &r.offset, &r.leaseOwner,
		&r.leaseUntil,
		&r.receive.okAt, &r.receive.faultAt, &r.receive.fault, &r.receive.failures, &r.receive.retryAt,
		&r.send.okAt, &r.send.faultAt, &r.send.fault, &r.send.failures, &r.send.retryAt)
	if errors.Is(err, sql.ErrNoRows) {
		return channelRow{}, err
	}
	return r, errx.Wrap("read a channel", err)
}

// restore rebuilds the channel and its state through the domain, with the
// organizations its audience names, in ID order.
func (r channelRow) restore(orgs []string) (application.StoredChannel, error) {
	fail := func(err error) (application.StoredChannel, error) {
		return application.StoredChannel{}, corrupt("read channel "+r.id, err)
	}
	rec, err := r.record(orgs)
	if err != nil {
		return fail(err)
	}
	c, err := domain.RestoreChannel(rec)
	if err != nil {
		return fail(err)
	}
	state, err := r.state()
	if err != nil {
		return fail(err)
	}
	if err := state.Check(); err != nil {
		return fail(err)
	}
	return application.StoredChannel{Channel: c, State: state}, nil
}

func (r channelRow) record(orgs []string) (domain.ChannelRecord, error) {
	rec := domain.ChannelRecord{
		Revision: domain.Revision(r.revision), Kind: domain.ChannelKind(r.kind), Direction: domain.ChannelDirection(r.direction),
		Paused: r.paused, Content: domain.ContentLevel(r.content), MinUrgency: domain.Urgency(r.urgency),
		Grace: time.Duration(r.grace) * time.Second, TimeZone: r.zone.String,
		Audience: domain.ChannelAudience{Kind: domain.AudienceKind(r.audience), Personal: r.audiencePersonal},
	}
	if r.quietStart.Valid {
		rec.Quiet = domain.QuietHours{Start: domain.DayMinute(r.quietStart.Int64), End: domain.DayMinute(r.quietEnd.Int64)}
	}
	var errs [7]error
	rec.ID, errs[0] = domain.ParseChannelID(r.id)
	rec.WorkspaceID, errs[1] = domain.ParseWorkspaceID(r.ws)
	rec.Name, errs[2] = domain.ParseChannelName(r.name)
	rec.Owner, errs[3] = domain.ParsePrincipalID(r.owner)
	rec.UpdatedBy, errs[4] = domain.ParsePrincipalID(r.updatedBy)
	rec.CreatedAt, errs[5] = parseTime(r.createdAt)
	rec.UpdatedAt, errs[6] = parseTime(r.updatedAt)
	for _, s := range orgs {
		id, err := domain.ParseOrganizationID(s)
		if err != nil {
			return domain.ChannelRecord{}, err
		}
		rec.Audience.Organizations = append(rec.Audience.Organizations, id)
	}
	return rec, errors.Join(errs[:]...)
}

func (r channelRow) state() (domain.ChannelState, error) {
	s := domain.ChannelState{
		Pairing: domain.ChannelPairing{
			Status: domain.PairingStatus(r.status), Generation: r.generation,
			Peer: domain.ChannelPeer{Conversation: r.conversation.String, Sender: r.sender.String},
		},
		Offset: r.offset, Lease: domain.ChannelLease{Owner: r.leaseOwner.String},
	}
	var errs [6]error
	if r.codeHash.Valid {
		s.Pairing.CodeHash, errs[0] = domain.ParsePairingCodeHash(r.codeHash.String)
	}
	s.Pairing.ExpiresAt, errs[1] = parseOptionalTime(r.expiresAt)
	s.Pairing.PairedAt, errs[2] = parseOptionalTime(r.pairedAt)
	s.Lease.Until, errs[3] = parseOptionalTime(r.leaseUntil)
	s.Receive, errs[4] = r.receive.restore()
	s.Send, errs[5] = r.send.restore()
	return s, errors.Join(errs[:]...)
}
