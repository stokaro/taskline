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

const digestColumns = `workspace_id,channel_id,created_at,generation,policy_revision,considered,included,last_considered,
	state,reason,attempts,not_before,provider_message,updated_at`

func (t txn) digestCursor(ctx context.Context, q application.DigestQuery) (after int64, ready bool, err error) {
	if q.Manifest != "" {
		return 0, true, nil
	}
	r := q.Channel
	d, err := scanDigest(t.tx.QueryRowContext(ctx, `SELECT `+digestColumns+` FROM context_digests
		WHERE workspace_id=? AND channel_id=? ORDER BY created_at DESC LIMIT 1`, r.WorkspaceID.String(), r.ID.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, err
	}
	if d.State == domain.DeliveryScheduled || d.State == domain.DeliveryAttempted || q.Now.Before(d.UpdatedAt.Add(r.Digest.Interval())) {
		return 0, false, nil
	}
	return d.LastConsidered, true, nil
}

func (t txn) DigestCandidates(ctx context.Context, q application.DigestQuery) ([]application.ContextChange, error) {
	r := q.Channel
	after, ready, err := t.digestCursor(ctx, q)
	if err != nil || !ready {
		return nil, err
	}
	// Rotate past denied items, then wrap to revisit them after a policy
	// change. A claim never substitutes newly eligible items into a retry.
	return queryAll(ctx, t.tx, "select unseen digest changes", scanContextChange, `
	SELECT c.sequence,c.item_id,c.item_revision,c.recorded_at,c.source_evidence_id,c.source_revision,'','',NULL
	FROM context_changes c
	JOIN context_items i ON i.workspace_id=c.workspace_id AND i.id=c.item_id
	`+attentionForChange+`
	WHERE c.workspace_id=?1 AND coalesce(i.task_id,i.group_id) IS NOT NULL
	AND c.sequence=(SELECT MAX(sequence) FROM context_changes WHERE workspace_id=?1 AND item_id=c.item_id)
	AND NOT EXISTS(SELECT 1 FROM context_change_reads WHERE workspace_id=?1 AND principal_id=?2
	 AND change_sequence=c.sequence AND seen_at IS NOT NULL)
	AND coalesce(`+changeTreatment+`,'') NOT IN ('suppress','defer')
	AND NOT EXISTS(SELECT 1 FROM context_digests d JOIN json_each(d.included) m ON m.value=c.sequence
	 WHERE d.workspace_id=?1 AND d.channel_id=?4 AND (d.state IN ('provider_accepted','unknown')
	    OR (d.state='failed' AND d.policy_revision=?8 AND d.generation=(
	        SELECT pairing_generation FROM channel_states WHERE workspace_id=?1 AND channel_id=?4))))
	AND (?5='' OR c.sequence IN (SELECT value FROM json_each(NULLIF(?5,''))))
	ORDER BY (c.sequence<=?6),c.sequence LIMIT ?7`, r.WorkspaceID.String(), r.Owner.String(), formatTime(q.Now),
		r.ID.String(), q.Manifest, after, q.Limit, r.Revision)
}

func (t txn) readDigest(ctx context.Context, key application.DeliveryKey) (application.ChannelDelivery, bool, error) {
	d, err := scanDigest(t.tx.QueryRowContext(ctx, `SELECT `+digestColumns+` FROM context_digests
	WHERE workspace_id=? AND channel_id=? AND created_at=?`, key.Workspace.String(), key.Channel.String(), formatTime(key.AlertAt)))
	if errors.Is(err, sql.ErrNoRows) {
		return application.ChannelDelivery{}, false, nil
	}
	return d, err == nil, err
}

func (t txn) saveDigest(ctx context.Context, d application.ChannelDelivery) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO context_digests (`+digestColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(workspace_id,channel_id,created_at) DO UPDATE SET state=excluded.state,reason=excluded.reason,
	attempts=excluded.attempts,not_before=excluded.not_before,provider_message=excluded.provider_message,
	updated_at=excluded.updated_at`, d.Workspace.String(), d.Channel.String(), formatTime(d.CreatedAt), d.Generation,
		d.PolicyRevision, d.Considered, d.Included, d.LastConsidered, string(d.State), nullable(d.Reason), d.Attempts,
		formatTime(d.NotBefore), nullable(d.ProviderMessage), formatTime(d.UpdatedAt))
	if err != nil {
		return errx.Wrap("save a context digest", err)
	}
	if d.State == domain.DeliveryAttempted && d.Attempts == 1 {
		return t.recordAdmission(ctx, d)
	}
	return nil
}

func scanDigest(row scanner) (application.ChannelDelivery, error) {
	var d application.ChannelDelivery
	var ws, channel, created, due, updated string
	var reason, message sql.NullString
	err := row.Scan(&ws, &channel, &created, &d.Generation, &d.PolicyRevision, &d.Considered, &d.Included, &d.LastConsidered, &d.State,
		&reason, &d.Attempts, &due, &message, &updated)
	if err != nil {
		return d, err
	}
	var errs [5]error
	d.Digest = true
	d.Reason, d.ProviderMessage = reason.String, message.String
	d.Workspace, errs[0] = domain.ParseWorkspaceID(ws)
	d.Channel, errs[1] = domain.ParseChannelID(channel)
	d.CreatedAt, errs[2] = parseTime(created)
	d.AlertAt = d.CreatedAt
	d.NotBefore, errs[3] = parseTime(due)
	d.UpdatedAt, errs[4] = parseTime(updated)
	return d, errors.Join(errs[:]...)
}

func restoreDigests(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "context digest", `SELECT channel_id,`+digestColumns+` FROM context_digests`, func(row scanner) error {
		_, err := scanDigest(row)
		return err
	})
	if err != nil {
		return err
	}
	// The receipt stores ordered, distinct IDs belonging to this workspace.
	var invalid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
	SELECT 1 FROM context_digests d JOIN channels ch ON ch.workspace_id=d.workspace_id AND ch.id=d.channel_id
	WHERE d.policy_revision>ch.revision
	OR d.last_considered NOT IN (SELECT value FROM json_each(d.considered))
	OR EXISTS (SELECT value FROM json_each(d.included) EXCEPT SELECT value FROM json_each(d.considered))
	OR d.considered<>(SELECT json_group_array(sequence) FROM (
	 SELECT sequence FROM context_changes WHERE workspace_id=d.workspace_id
	 AND sequence IN (SELECT value FROM json_each(d.considered) WHERE type='integer') ORDER BY sequence))
	OR d.included<>(SELECT json_group_array(sequence) FROM (
	 SELECT sequence FROM context_changes WHERE workspace_id=d.workspace_id
	 AND sequence IN (SELECT value FROM json_each(d.included) WHERE type='integer') ORDER BY sequence)))`).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return errors.New("invalid context digest receipt")
	}
	return nil
}

func closeRestoredDigests(ctx context.Context, tx *sql.Tx, keepFuture string) error {
	_, err := tx.ExecContext(ctx, `UPDATE context_digests
		SET reason=CASE state WHEN 'scheduled' THEN 'restored' ELSE reason END,
		state=CASE state WHEN 'scheduled' THEN 'canceled' ELSE 'unknown' END
		WHERE state IN ('scheduled','attempted') AND (?1='' OR attempts>0 OR not_before<=?1)`, keepFuture)
	return errx.Wrap("close restored context digests", err)
}

func (t txn) recordAdmission(ctx context.Context, d application.ChannelDelivery) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM digest_admissions WHERE workspace_id=? AND admitted_at<=?`,
		d.Workspace.String(), formatTime(d.UpdatedAt.Add(-time.Hour))); err != nil {
		return errx.Wrap("expire digest admissions", err)
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO digest_admissions(workspace_id,channel_id,created_at,admitted_at)
	VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, d.Workspace.String(), d.Channel.String(), formatTime(d.CreatedAt), formatTime(d.UpdatedAt))
	return errx.Wrap("admit a context digest", err)
}

func restoreDigestAdmissions(ctx context.Context, tx *sql.Tx) error {
	const query = `SELECT channel_id,channel_id,created_at,admitted_at FROM digest_admissions`
	return eachRecord(ctx, tx, "digest admission", query, func(row scanner) error {
		var id, created, admitted string
		if err := row.Scan(&id, &created, &admitted); err != nil {
			return err
		}
		_, idErr := domain.ParseChannelID(id)
		_, startErr := parseTime(created)
		_, admissionErr := parseTime(admitted)
		return errors.Join(idErr, startErr, admissionErr)
	})
}
