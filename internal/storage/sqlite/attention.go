package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const attentionColumns = `scope, subject_id, revision, treatment, reason, recorded_at, expires_at`

func (t txn) Attention(ctx context.Context, q application.AttentionQuery) (*application.AttentionRule, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+attentionColumns+` FROM attention_preferences
	WHERE workspace_id=?1 AND principal_id=?2 AND scope=?3 AND subject_id=?4 AND (?5=0 OR revision=?5)
	ORDER BY revision DESC LIMIT 1`, q.Workspace.String(), q.Principal.String(), q.Kind, q.ID, q.Revision)
	r, err := scanAttention(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, application.ErrNotFound
	}
	return r, err
}

func scanAttention(row scanner) (*application.AttentionRule, error) {
	var r application.AttentionRule
	var recorded string
	var until sql.NullString
	err := row.Scan(&r.Kind, &r.ID, &r.Revision, &r.Treatment, &r.Reason, &recorded, &until)
	if err != nil {
		return nil, err
	}
	r.RecordedAt, err = parseTime(recorded)
	if err != nil {
		return nil, err
	}
	r.Until, err = parseOptionalTime(until)
	if err != nil {
		return nil, err
	}
	return &r, r.Check()
}

func (t txn) AppendAttention(ctx context.Context, q application.AttentionQuery, r application.AttentionRule) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO attention_preferences (workspace_id,principal_id,`+attentionColumns+`)
	VALUES(?,?,?,?,?,?,?,?,?)`, q.Workspace.String(), q.Principal.String(), r.Kind, r.ID, r.Revision, r.Treatment, r.Reason,
		formatTime(r.RecordedAt), nullableTime(r.Until))
	return insertError("append attention preference", err)
}

func restoreAttention(ctx context.Context, tx *sql.Tx) error {
	const query = `SELECT subject_id,` + attentionColumns + ` FROM attention_preferences`
	err := eachRecord(ctx, tx, "attention preference", query, func(row scanner) error {
		_, err := scanAttention(row)
		return err
	})
	if err != nil {
		return err
	}
	var broken bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM attention_preferences
	GROUP BY workspace_id,principal_id,scope,subject_id HAVING COUNT(*)<>MAX(revision))`).Scan(&broken)
	if err != nil {
		return err
	}
	if broken {
		return errors.New("missing attention preference revision")
	}
	return nil
}

// Rank the complete candidate set before slicing it. Keep the cursor
// proposal in the ranking even when it was decided on the previous page.
func (t txn) AttentionProposals(
	ctx context.Context, ws domain.WorkspaceID, f application.ProposalFilter, limit int,
) ([]application.ReviewEntry, error) {
	const query = `WITH ranked AS (
	SELECT p.id,p.created_at,p.state,coalesce('task:'||t.id,'candidate:'||c.id,
	    (SELECT 'group:'||json_extract(proof,'$.group') FROM flow_evaluations
	     WHERE workspace_id=p.workspace_id AND evidence_id=e.id AND revision=e.revision AND outcome='grouped'
	     ORDER BY observed_at DESC, flow_id LIMIT 1),'proposal:'||p.id) AS topic,
	 CASE WHEN t.urgency='urgent' THEN 4
	      WHEN t.urgency='high' THEN 3
	      WHEN e.due_date IS NOT NULL OR e.due_at IS NOT NULL OR t.deadline_kind<>'none' THEN 2
	      WHEN e.state<>'present' OR e.content_removed_at IS NOT NULL THEN 2
	      WHEN coalesce(topic.treatment,a.treatment)='suppress' THEN 0
	      ELSE 1 END AS priority
	FROM capture_proposals p
	JOIN source_evidence e ON e.workspace_id=p.workspace_id AND e.id=p.evidence_id
	LEFT JOIN attention_heads a ON a.workspace_id=p.workspace_id AND a.principal_id=?2
	 AND a.scope='source' AND a.subject_id=e.connection_id AND (a.expires_at IS NULL OR a.expires_at>?3)
	LEFT JOIN proposal_candidates c ON c.workspace_id=p.workspace_id AND c.id=(
	 SELECT candidate_id FROM proposal_identity_decisions d WHERE d.workspace_id=p.workspace_id AND d.proposal_id=p.id
	 ORDER BY revision DESC LIMIT 1)
	LEFT JOIN task_aliases m ON m.workspace_id=p.workspace_id AND m.member_id=c.task_id
	LEFT JOIN tasks t ON t.workspace_id=p.workspace_id AND t.id=coalesce(m.canonical_id,c.task_id)
	LEFT JOIN attention_heads topic ON topic.workspace_id=p.workspace_id AND topic.principal_id=?2
	 AND topic.scope='task' AND topic.subject_id=t.id AND (topic.expires_at IS NULL OR topic.expires_at>?3)
	WHERE p.workspace_id=?1 AND (p.state='pending' OR p.id=?4))
	, grouped AS (
	  SELECT id,topic,priority,created_at,
	    row_number() OVER (PARTITION BY topic ORDER BY priority DESC,created_at DESC,id DESC) AS position,
	    count(*) OVER (PARTITION BY topic) AS members
	  FROM ranked WHERE state='pending' AND (priority=0)=?5)
	SELECT id,members FROM grouped
	WHERE ((?7='' AND position=1) OR topic=(SELECT topic FROM grouped WHERE id=?7))
	AND (?4='' OR (priority,created_at,id)<(SELECT priority,created_at,id FROM ranked WHERE id=?4))
	ORDER BY priority DESC,created_at DESC,id DESC LIMIT ?6`
	return queryAll(ctx, t.tx, "list prioritized proposals", scanReviewEntry, query, ws.String(), f.Principal.String(), formatTime(f.At),
		f.BeforeID.String(), f.Attention == "held", limit, f.RelatedTo.String())
}

// Use the same rule for context review and delivery. A narrower topic
// wins over a source. A source may quiet a statement only if it accounts
// for every citation. Invalidation, conflict and deadline signals bypass
// broad rules. Exact feedback remains independent.
const attentionForChange = `
 JOIN context_item_versions v ON v.workspace_id=c.workspace_id AND v.item_id=c.item_id AND v.revision=c.item_revision
 LEFT JOIN tasks t ON t.workspace_id=c.workspace_id AND c.target_kind='task' AND t.id=c.target_id
 LEFT JOIN attention_heads topic ON topic.workspace_id=c.workspace_id AND topic.principal_id=?2
   AND topic.scope=c.target_kind AND topic.subject_id=c.target_id AND (topic.expires_at IS NULL OR topic.expires_at>?3)
 LEFT JOIN attention_heads source ON source.workspace_id=c.workspace_id AND source.principal_id=?2
   AND source.scope='source' AND (source.expires_at IS NULL OR source.expires_at>?3) AND source.subject_id=(
    SELECT min(e.connection_id) FROM context_item_evidence d
    JOIN source_evidence e ON e.workspace_id=d.workspace_id AND e.id=d.evidence_id
    WHERE d.workspace_id=c.workspace_id AND d.item_id=c.item_id AND d.item_revision=c.item_revision
    HAVING count(DISTINCT e.connection_id)=1)
 LEFT JOIN context_feedback f ON f.sequence=(
    SELECT MAX(sequence) FROM context_feedback WHERE workspace_id=?1 AND principal_id=?2 AND change_sequence=c.sequence)
`

const changeTreatment = `CASE
 WHEN f.action='suppress' OR (f.action='defer' AND f.defer_until>?3) THEN f.action
 WHEN f.action='restore' AND f.recorded_at>=coalesce(topic.recorded_at,source.recorded_at,'') THEN 'restore'
 WHEN c.source_revision IS NOT NULL OR v.state<>'current' OR t.urgency IN ('high','urgent') OR t.deadline_kind<>'none' THEN ''
 WHEN EXISTS (SELECT 1 FROM context_item_evidence citation
   JOIN source_evidence e ON e.workspace_id=citation.workspace_id AND e.id=citation.evidence_id
   WHERE citation.workspace_id=c.workspace_id AND citation.item_id=c.item_id AND citation.item_revision=c.item_revision
     AND (e.due_at IS NOT NULL OR e.due_date IS NOT NULL OR e.state<>'present' OR e.content_removed_at IS NOT NULL)) THEN ''
 ELSE nullif(coalesce(topic.treatment,source.treatment,''),'surface') END`

func scanReviewEntry(row scanner) (application.ReviewEntry, error) {
	var id string
	var r application.ReviewEntry
	if err := row.Scan(&id, &r.Count); err != nil {
		return r, err
	}
	var err error
	r.ID, err = domain.ParseProposalID(id)
	return r, err
}
