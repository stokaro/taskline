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

const deliveryColumns = `workspace_id, channel_id, occurrence_id, alert_at, generation, task_id, state, reason, attempts, not_before,
       provider_message, created_at, updated_at`

func (t txn) ChannelDelivery(ctx context.Context, key application.DeliveryKey) (application.ChannelDelivery, bool, error) {
	if key.Digest {
		return t.readDigest(ctx, key)
	}
	d, err := scanDelivery(t.tx.QueryRowContext(ctx,
		`SELECT `+deliveryColumns+` FROM channel_deliveries
		  WHERE workspace_id = ? AND channel_id = ? AND occurrence_id = ? AND alert_at = ?`,
		key.Workspace.String(), key.Channel.String(), key.Occurrence.String(), formatTime(key.AlertAt)))
	if errors.Is(err, sql.ErrNoRows) {
		return application.ChannelDelivery{}, false, nil
	}
	return d, err == nil, err
}

func (t txn) OpenChannelDeliveries(
	ctx context.Context, ws domain.WorkspaceID, state domain.DeliveryState, by time.Time, limit int,
) ([]application.ChannelDelivery, error) {
	alerts, err := queryAll(ctx, t.tx, "list channel deliveries", scanDelivery,
		`SELECT `+deliveryColumns+` FROM channel_deliveries
		  WHERE workspace_id = ? AND state = ? AND not_before <= ?
		  ORDER BY not_before, channel_id, occurrence_id LIMIT ?`,
		ws.String(), string(state), formatTime(by), limit)
	if err != nil {
		return nil, err
	}
	// Charge a batch once at its first claim. Retries keep that slot.
	// Keep excess batches due, oldest first. Explicit alerts and
	// recovery of interrupted sends do not spend this allowance.
	digests, err := queryAll(ctx, t.tx, "list due context digests", scanDigest,
		`SELECT `+digestColumns+` FROM context_digests WHERE workspace_id=?1 AND state=?2 AND not_before<=?3
		AND (?2<>'scheduled' OR attempts>0 OR (SELECT COUNT(*) FROM digest_admissions
		  WHERE workspace_id=?1 AND admitted_at>?4) < ?5)
		ORDER BY not_before, created_at, channel_id LIMIT ?6`, ws.String(), string(state), formatTime(by), formatTime(by.Add(-time.Hour)),
		application.MaxHourlyDigests, limit-len(alerts))
	return append(alerts, digests...), err
}

func (t txn) SaveChannelDelivery(ctx context.Context, d application.ChannelDelivery) error {
	if d.Digest {
		return t.saveDigest(ctx, d)
	}
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO channel_deliveries (`+deliveryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (workspace_id, channel_id, occurrence_id, alert_at) DO UPDATE
		    SET generation = excluded.generation, task_id = excluded.task_id, state = excluded.state, reason = excluded.reason,
		        attempts = excluded.attempts, not_before = excluded.not_before, provider_message = excluded.provider_message,
		        updated_at = excluded.updated_at`,
		d.Workspace.String(), d.Channel.String(), d.Occurrence.String(), formatTime(d.AlertAt), d.Generation, d.Task.String(),
		string(d.State), nullable(d.Reason), d.Attempts, formatTime(d.NotBefore), nullable(d.ProviderMessage),
		formatTime(d.CreatedAt), formatTime(d.UpdatedAt))
	return errx.Wrap("save a channel delivery", err)
}

func scanDelivery(row scanner) (application.ChannelDelivery, error) {
	var (
		d                                        application.ChannelDelivery
		ws, channel, occurrence, task, state     string
		alertAt, notBefore, createdAt, updatedAt string
		reason, message                          sql.NullString
	)
	err := row.Scan(&ws, &channel, &occurrence, &alertAt, &d.Generation, &task, &state, &reason, &d.Attempts, &notBefore, &message,
		&createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return application.ChannelDelivery{}, err
	}
	if err != nil {
		return application.ChannelDelivery{}, errx.Wrap("read a channel delivery", err)
	}
	d.State, d.Reason, d.ProviderMessage = domain.DeliveryState(state), reason.String, message.String
	var errs [8]error
	d.Workspace, errs[0] = domain.ParseWorkspaceID(ws)
	d.Channel, errs[1] = domain.ParseChannelID(channel)
	d.Occurrence, errs[2] = domain.ParseOccurrenceID(occurrence)
	d.Task, errs[3] = domain.ParseTaskID(task)
	d.AlertAt, errs[4] = parseTime(alertAt)
	d.NotBefore, errs[5] = parseTime(notBefore)
	d.CreatedAt, errs[6] = parseTime(createdAt)
	d.UpdatedAt, errs[7] = parseTime(updatedAt)
	if !d.State.Valid() {
		errs[0] = errors.Join(errs[0], errors.New("unknown delivery state "+state))
	}
	if joined := errors.Join(errs[:]...); joined != nil {
		return application.ChannelDelivery{}, corrupt("read a channel delivery", joined)
	}
	return d, nil
}
