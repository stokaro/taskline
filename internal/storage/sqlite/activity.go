package sqlite

import (
	"context"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// ReviewMetrics aggregates only on demand. A command receipt counts one
// applied review even if it named many changes or the reply was retried.
func (t txn) ReviewMetrics(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (application.ReviewMetrics, error) {
	var out application.ReviewMetrics
	err := t.tx.QueryRowContext(ctx, `
 SELECT
   (SELECT count(*) FROM capture_proposals WHERE workspace_id=?1 AND state='pending'),
   (SELECT count(*) FROM capture_proposals WHERE workspace_id=?1 AND state='accepted'),
   (SELECT count(*) FROM capture_proposals WHERE workspace_id=?1 AND state='dismissed'),
   (SELECT count(*) FROM proposal_identity_decisions WHERE workspace_id=?1 AND candidate_id IS NOT NULL),
   (SELECT count(*) FROM proposal_identity_decisions WHERE workspace_id=?1 AND candidate_id IS NULL),
   (SELECT count(*) FROM context_change_reads WHERE workspace_id=?1 AND principal_id=?2 AND seen_at IS NOT NULL),
   (SELECT count(*) FROM context_feedback WHERE workspace_id=?1 AND principal_id=?2 AND action='defer'),
   (SELECT count(*) FROM context_feedback WHERE workspace_id=?1 AND principal_id=?2 AND action='suppress'),
   (SELECT count(*) FROM reminder_occurrences o JOIN reminders r ON r.workspace_id=o.workspace_id AND r.id=o.reminder_id
       WHERE o.workspace_id=?1 AND r.recipient_id=?2),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied'
       AND command_type IN ('proposals.accept','proposals.dismiss','proposals.attach','proposals.associate',
         'proposals.separate','context_items.record','context.mark_seen','context.feedback','reviews.set','reviews.resolve')),
   count(*) FILTER (WHERE r.purpose='acquisition'),coalesce(sum(a.charged) FILTER (WHERE r.purpose='acquisition'),0),
   count(*) FILTER (WHERE r.purpose='analysis'),coalesce(sum(a.charged) FILTER (WHERE r.purpose='analysis'),0),
   count(*) FILTER (WHERE a.accounting IN ('unavailable','estimated')),count(*) FILTER (WHERE a.state='open')
 FROM inference_reservations a JOIN inference_runs r ON r.workspace_id=a.workspace_id AND r.id=a.run_id
 WHERE a.workspace_id=?1`, ws.String(), p.String()).Scan(
		&out.Pending, &out.Accepted, &out.Dismissed, &out.Associations, &out.Separations, &out.ChangesSeen,
		&out.Deferred, &out.Suppressed, &out.ReminderOccurrences, &out.ReviewCommands, &out.AcquisitionAttempts,
		&out.AcquisitionCharged, &out.AnalysisAttempts, &out.AnalysisCharged, &out.UnmeasuredAttempts, &out.OpenReservations)
	if err != nil {
		return application.ReviewMetrics{}, errx.Wrap("read review and budget counters", err)
	}
	return out, nil
}
