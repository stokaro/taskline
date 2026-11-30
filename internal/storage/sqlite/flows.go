package sqlite

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

func (t txn) FlowHead(ctx context.Context, ws domain.WorkspaceID, id string) (application.FlowHead, error) {
	var active, previous sql.NullInt64
	var record string
	head := application.FlowHead{Workspace: ws, ID: id}
	err := t.tx.QueryRowContext(ctx, `SELECT record_id, revision, latest_version, active_version, previous_version
		FROM flow_heads WHERE workspace_id = ? AND flow_id = ?`, ws.String(), id).
		Scan(&record, &head.Revision, &head.Latest, &active, &previous)
	if err != nil {
		return application.FlowHead{}, flowReadError(err)
	}
	head.RecordID, err = domain.ParseFlowRecordID(record)
	if err != nil {
		return application.FlowHead{}, corrupt("read flow record ID", err)
	}
	head.Active, head.Previous = active.Int64, previous.Int64
	return head, nil
}

func (t txn) FlowVersion(ctx context.Context, ws domain.WorkspaceID, id string, version int64) (application.FlowVersion, error) {
	v := application.FlowVersion{Workspace: ws, ID: id, Version: version}
	var fixture, author, createdAt string
	var shadow sql.NullString
	err := t.tx.QueryRowContext(ctx, `SELECT definition, fixture, shadow, author_id, created_at
		FROM flow_versions WHERE workspace_id = ? AND flow_id = ? AND version = ?`, ws.String(), id, version).
		Scan(&v.Definition, &fixture, &shadow, &author, &createdAt)
	if err != nil {
		return application.FlowVersion{}, flowReadError(err)
	}
	v.Author, err = domain.ParsePrincipalID(author)
	if err != nil {
		return application.FlowVersion{}, corrupt("read flow author", err)
	}
	v.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return application.FlowVersion{}, corrupt("read flow creation time", err)
	}
	if err := readFlowProofs(&v, fixture, shadow.String); err != nil {
		return application.FlowVersion{}, err
	}
	return v, nil
}

func flowReadError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return errx.Classify(errors.New("the flow or version does not exist"), application.ErrNotFound)
	}
	return err
}

func readFlowProofs(v *application.FlowVersion, fixture, shadow string) error {
	if err := json.Unmarshal([]byte(fixture), &v.Fixture, json.RejectUnknownMembers(true)); err != nil {
		return corrupt("read flow fixture proof", err)
	}
	if shadow != "" {
		if err := json.Unmarshal([]byte(shadow), &v.Shadow, json.RejectUnknownMembers(true)); err != nil {
			return corrupt("read flow shadow proof", err)
		}
	}
	if _, err := v.Rule(); err != nil {
		return corrupt("read flow definition", err)
	}
	return nil
}

func (t txn) InsertFlowVersion(ctx context.Context, v application.FlowVersion) error {
	fixture, err := json.Marshal(v.Fixture)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO flow_versions (workspace_id, flow_id, version, definition, fixture, author_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, v.Workspace.String(), v.ID, v.Version, v.Definition, string(fixture),
		v.Author.String(), formatTime(v.CreatedAt))
	return insertError("insert flow version", err)
}

func (t txn) SetFlowShadow(ctx context.Context, v application.FlowVersion, proof flows.Proof) error {
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(ctx, `UPDATE flow_versions SET shadow = ? WHERE workspace_id = ? AND flow_id = ? AND version = ?`,
		string(encoded), v.Workspace.String(), v.ID, v.Version)
	return oneRow("record flow shadow", res, err)
}

func (t txn) WriteFlowHead(ctx context.Context, head application.FlowHead, expected domain.Revision) error {
	active := sql.NullInt64{Int64: head.Active, Valid: head.Active != 0}
	previous := sql.NullInt64{Int64: head.Previous, Valid: head.Previous != 0}
	query := `INSERT INTO flow_heads (workspace_id, flow_id, record_id, revision, latest_version, active_version, previous_version)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	args := []any{head.Workspace.String(), head.ID, head.RecordID.String(), head.Revision, head.Latest, active, previous}
	if expected != 0 {
		query = `UPDATE flow_heads SET revision = ?, latest_version = ?, active_version = ?, previous_version = ?
			WHERE workspace_id = ? AND flow_id = ? AND revision = ?`
		args = []any{head.Revision, head.Latest, active, previous, head.Workspace.String(), head.ID, expected}
	}
	res, err := t.tx.ExecContext(ctx, query, args...)
	return oneRow("write flow selection", res, err)
}

func (t txn) ActiveFlowForScope(ctx context.Context, scope application.FlowScope) (application.FlowVersion, bool, error) {
	var id string
	var version int64
	err := t.tx.QueryRowContext(ctx, `SELECT flow_id, version FROM flow_active_scopes
		WHERE workspace_id = ? AND connection_id = ? AND resource = ?`,
		scope.Workspace.String(), scope.Connection.String(), scope.Resource).Scan(&id, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return application.FlowVersion{}, false, nil
	}
	if err != nil {
		return application.FlowVersion{}, false, err
	}
	v, err := t.FlowVersion(ctx, scope.Workspace, id, version)
	return v, err == nil, err
}

func (t txn) BindActiveFlow(ctx context.Context, scope application.FlowScope, id string, version int64) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO flow_active_scopes (workspace_id, connection_id, resource, flow_id, version)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, flow_id) DO UPDATE SET
		    connection_id = excluded.connection_id, resource = excluded.resource, version = excluded.version`,
		scope.Workspace.String(), scope.Connection.String(), scope.Resource, id, version)
	err = insertError("bind the active flow to its source scope", err)
	if errors.Is(err, application.ErrDuplicate) {
		return domain.Invalid("resource", domain.ReasonDuplicate, "the source scope already has a selected flow")
	}
	return err
}

func (t txn) RecordFlowEvaluation(ctx context.Context, run application.FlowEvaluation) error {
	proof, err := json.Marshal(run.Proof)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO flow_evaluations (workspace_id, connection_id, resource, flow_id, version,
		evidence_id, revision, proof, outcome, observed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.Scope.Workspace.String(), run.Scope.Connection.String(), run.Scope.Resource, run.FlowID, run.Version,
		run.Evidence.String(), run.Revision, string(proof), run.Outcome, formatTime(run.ObservedAt))
	return insertError("record the flow evaluation", err)
}

func (t txn) FlowEvaluations(ctx context.Context, ws domain.WorkspaceID, id string, limit int) ([]application.FlowEvaluation, error) {
	return queryAll(ctx, t.tx, "list flow evaluations", func(row scanner) (application.FlowEvaluation, error) {
		run, err := scanFlowEvaluation(row)
		run.Scope.Workspace, run.FlowID = ws, id
		return run, err
	}, `SELECT connection_id, resource, version, evidence_id, revision, proof, outcome, observed_at
		FROM flow_evaluations WHERE workspace_id = ? AND flow_id = ?
		ORDER BY observed_at DESC, evidence_id, revision DESC LIMIT ?`, ws.String(), id, limit)
}

func (t txn) FlowReviewGroup(
	ctx context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, revision domain.Revision,
) (string, error) {
	var group string
	err := t.tx.QueryRowContext(ctx, `SELECT json_extract(proof, '$.group') FROM flow_evaluations
		WHERE workspace_id = ? AND evidence_id = ? AND revision = ? AND outcome = 'grouped'
		ORDER BY observed_at DESC, flow_id LIMIT 1`, ws.String(), evidence.String(), revision).Scan(&group)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return group, errx.Wrap("read the proposal review group", err)
}

func scanFlowEvaluation(row scanner) (application.FlowEvaluation, error) {
	var run application.FlowEvaluation
	var connection, evidence, proof, observed string
	err := row.Scan(&connection, &run.Scope.Resource, &run.Version, &evidence, &run.Revision, &proof, &run.Outcome, &observed)
	if err != nil {
		return run, err
	}
	if run.Scope.Connection, err = domain.ParseSourceConnectionID(connection); err != nil {
		return run, corrupt("read flow evaluation connection", err)
	}
	if run.Evidence, err = domain.ParseEvidenceID(evidence); err != nil {
		return run, corrupt("read flow evaluation evidence", err)
	}
	if run.ObservedAt, err = parseTime(observed); err != nil {
		return run, corrupt("read flow evaluation time", err)
	}
	if err := json.Unmarshal([]byte(proof), &run.Proof, json.RejectUnknownMembers(true)); err != nil {
		return run, corrupt("read flow evaluation proof", err)
	}
	return run, nil
}
