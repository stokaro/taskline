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
   coalesce(max(r.created_at) FILTER (WHERE r.purpose='analysis'),''),
   count(DISTINCT r.id) FILTER (WHERE r.reanalysis<>''),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied' AND command_type='tasks.update'),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied' AND command_type='tasks.merge'),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied' AND command_type='tasks.split'),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied' AND command_type='tasks.snooze'),
   (SELECT count(*) FROM command_receipts WHERE workspace_id=?1 AND actor_id=?2 AND outcome='applied' AND command_type='attention.set'),
   (SELECT count(*) FROM context_changes WHERE workspace_id=?1),
   (SELECT count(*) FROM context_digests d JOIN channels ch ON ch.workspace_id=d.workspace_id AND ch.id=d.channel_id
       WHERE d.workspace_id=?1 AND ch.owner_id=?2 AND d.state='provider_accepted'),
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
         'proposals.separate','context_items.record','context.mark_seen','context.feedback','reviews.set','reviews.resolve',
         'tasks.merge','tasks.split','tasks.snooze','attention.set')),
   count(*) FILTER (WHERE r.purpose='acquisition'),coalesce(sum(a.charged) FILTER (WHERE r.purpose='acquisition'),0),
   count(*) FILTER (WHERE r.purpose='analysis'),coalesce(sum(a.charged) FILTER (WHERE r.purpose='analysis'),0),
   count(*) FILTER (WHERE a.accounting IN ('unavailable','estimated')),count(*) FILTER (WHERE a.state='open'),
   count(*) FILTER (WHERE r.purpose='acquisition' AND a.accounting='measured'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='acquisition' AND a.accounting='measured'),0),
   count(*) FILTER (WHERE r.purpose='acquisition' AND a.accounting='estimated'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='acquisition' AND a.accounting='estimated'),0),
   count(*) FILTER (WHERE r.purpose='acquisition' AND a.accounting='unavailable'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='acquisition' AND a.accounting='unavailable'),0),
   count(*) FILTER (WHERE r.purpose='acquisition' AND a.state='open'),
   coalesce(sum(a.tokens) FILTER (WHERE r.purpose='acquisition' AND a.state='open'),0),
   count(*) FILTER (WHERE r.purpose='analysis' AND a.accounting='measured'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='analysis' AND a.accounting='measured'),0),
   count(*) FILTER (WHERE r.purpose='analysis' AND a.accounting='estimated'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='analysis' AND a.accounting='estimated'),0),
   count(*) FILTER (WHERE r.purpose='analysis' AND a.accounting='unavailable'),
   coalesce(sum(a.charged) FILTER (WHERE r.purpose='analysis' AND a.accounting='unavailable'),0),
   count(*) FILTER (WHERE r.purpose='analysis' AND a.state='open'),
   coalesce(sum(a.tokens) FILTER (WHERE r.purpose='analysis' AND a.state='open'),0)
 FROM inference_reservations a JOIN inference_runs r ON r.workspace_id=a.workspace_id AND r.id=a.run_id
 WHERE a.workspace_id=?1`, ws.String(), p.String()).Scan(
		&out.LastAnalysisAt, &out.ReanalysisRuns,
		&out.TaskEdits, &out.Merges, &out.Splits, &out.Snoozes, &out.PreferenceChanges, &out.MaterialChanges, &out.AcceptedDigests,
		&out.Pending, &out.Accepted, &out.Dismissed, &out.Associations, &out.Separations, &out.ChangesSeen,
		&out.Deferred, &out.Suppressed, &out.ReminderOccurrences, &out.ReviewCommands, &out.AcquisitionAttempts,
		&out.AcquisitionCharged, &out.AnalysisAttempts, &out.AnalysisCharged, &out.UnmeasuredAttempts, &out.OpenReservations,
		&out.AcquisitionUsage.Measured, &out.AcquisitionUsage.MeasuredTokens,
		&out.AcquisitionUsage.Estimated, &out.AcquisitionUsage.EstimatedTokens,
		&out.AcquisitionUsage.Unavailable, &out.AcquisitionUsage.UnavailableCharged,
		&out.AcquisitionUsage.Open, &out.AcquisitionUsage.ReservedTokens,
		&out.AnalysisUsage.Measured, &out.AnalysisUsage.MeasuredTokens,
		&out.AnalysisUsage.Estimated, &out.AnalysisUsage.EstimatedTokens,
		&out.AnalysisUsage.Unavailable, &out.AnalysisUsage.UnavailableCharged,
		&out.AnalysisUsage.Open, &out.AnalysisUsage.ReservedTokens)
	if err != nil {
		return application.ReviewMetrics{}, errx.Wrap("read review and budget counters", err)
	}
	return out, nil
}
