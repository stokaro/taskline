package sqlite

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) AssistancePolicy(ctx context.Context, ws domain.WorkspaceID, group domain.GroupID) (application.AssistancePolicy, error) {
	p, err := scanAssistance(t.tx.QueryRowContext(ctx, `SELECT workspace_id, group_id, revision, exclusions FROM assistance_preferences
 WHERE workspace_id=? AND group_id=?`, ws.String(), group.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.AssistancePolicy{Workspace: ws.String(), Group: group.String()}, nil
	}
	return p, err
}

func scanAssistance(row scanner) (application.AssistancePolicy, error) {
	var p application.AssistancePolicy
	var raw string
	if err := row.Scan(&p.Workspace, &p.Group, &p.Revision, &raw); err != nil {
		return p, err
	}
	if strings.TrimSpace(raw) == "null" {
		return p, domain.ErrCorruptRecord
	}
	if err := json.Unmarshal([]byte(raw), &p.Excluded); err != nil {
		return p, err
	}
	return p, p.Check()
}

func (t txn) SaveAssistancePolicy(ctx context.Context, p application.AssistancePolicy) error {
	raw, err := json.Marshal(p.Excluded)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO assistance_preferences(workspace_id,group_id,revision,exclusions) VALUES (?,?,?,?)
 ON CONFLICT(workspace_id,group_id) DO UPDATE SET revision=excluded.revision,exclusions=excluded.exclusions`,
		p.Workspace, p.Group, p.Revision, string(raw))
	return insertError("save assistance preferences", err)
}

func restoreAssistance(ctx context.Context, tx *sql.Tx) error {
	const query = `SELECT workspace_id, workspace_id,group_id,revision,exclusions FROM assistance_preferences`
	return eachRecord(ctx, tx, "assistance preferences", query, func(row scanner) error {
		_, err := scanAssistance(row)
		return err
	})
}

func (t txn) Guide(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID, fingerprint [32]byte) (application.GuideChoice, error) {
	var fields string
	var result application.GuideChoice
	err := t.tx.QueryRowContext(ctx, `SELECT fields,run_id,credential_id FROM collection_guides
 WHERE workspace_id=? AND task_id=? AND fingerprint=?`,
		ws.String(), id.String(), fingerprint[:]).Scan(&fields, &result.RunID, &result.CredentialID)
	if errors.Is(err, sql.ErrNoRows) {
		return application.GuideChoice{}, nil
	}
	if err != nil {
		return result, err
	}
	result.Fields = strings.Split(fields, ",")
	return result, result.Check()
}

func (t txn) SaveGuide(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID,
	fingerprint [32]byte, g application.GuideChoice,
) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO collection_guides(workspace_id,task_id,fingerprint,fields,run_id,credential_id)
 VALUES (?,?,?,?,?,?)
 ON CONFLICT(workspace_id,task_id) DO UPDATE SET fingerprint=excluded.fingerprint,fields=excluded.fields,run_id=excluded.run_id,
 credential_id=excluded.credential_id`, ws.String(), id.String(), fingerprint[:], strings.Join(g.Fields, ","), g.RunID, g.CredentialID)
	return insertError("save collection guide", err)
}
