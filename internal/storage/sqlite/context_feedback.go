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

func (t txn) RecordContextFeedback(ctx context.Context, q application.ContextChangeQuery, id int64,
	d application.FeedbackDecision, now time.Time,
) error {
	var until any
	if d.DeferSeconds > 0 {
		until = formatTime(now.Add(time.Duration(d.DeferSeconds) * time.Second))
	}
	result, err := t.tx.ExecContext(ctx, `INSERT INTO context_feedback
 (workspace_id,principal_id,change_sequence,action,recorded_at,defer_until,reason)
 SELECT r.workspace_id,r.principal_id,r.change_sequence,?,?,?,?
 FROM context_change_reads r JOIN context_changes c ON r.workspace_id=c.workspace_id AND r.change_sequence=c.sequence
 WHERE r.workspace_id=? AND r.principal_id=? AND r.change_sequence=? AND c.target_kind=? AND c.target_id=? AND r.seen_at IS NULL`,
		d.Action, formatTime(now), until, d.Reason, q.Workspace.String(), q.Principal.String(), id, q.Target.Kind(), q.Target.ID())
	if err != nil {
		return insertError("record context feedback", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return errx.Wrap("count feedback records", err)
	}
	if n != 1 {
		return domain.Invalid("change_ids", domain.ReasonInvalidValue, "choose exposed, unseen changes in this context")
	}
	return nil
}

func restoreContextFeedback(row scanner) error {
	var d application.FeedbackDecision
	var stamp string
	var until sql.NullString
	if err := row.Scan(&d.Action, &stamp, &until, &d.Reason); err != nil {
		return err
	}
	at, err := parseTime(stamp)
	if err != nil {
		return err
	}
	if until.Valid {
		end, err := parseTime(until.String)
		if err != nil {
			return err
		}
		if end.Sub(at)%time.Second != 0 {
			return errors.New("invalid feedback delay")
		}
		d.DeferSeconds = int64(end.Sub(at) / time.Second)
	}
	return d.Check()
}
