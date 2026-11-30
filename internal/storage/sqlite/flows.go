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
