package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

const edgeColumns = `id, workspace_id, task_id, field, relation, source_origin_id, actor_id, client_kind, client_id, client_name,
       run_ref, input_revision, output_revision, organization_assignment, organization_id, created_at`

func (t txn) InsertProvenanceEdge(ctx context.Context, e domain.ProvenanceEdge) error {
	r := e.Record()
	var assignment sql.NullString
	if r.Assignment != (domain.TaskOrganization{}) {
		assignment = sql.NullString{String: string(r.Assignment.Assignment), Valid: true}
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO provenance_edges (`+edgeColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), r.TaskID.String(), nullable(r.Field), string(r.Relation),
		nullable(r.SourceOrigin.String()), r.Author.Principal.String(), string(r.Author.Kind),
		nullable(r.Author.Client.String()), nullable(r.Author.ClientName), nullable(r.RunRef),
		int64(r.InputRevision), int64(r.OutputRevision), assignment,
		nullable(r.Assignment.ID.String()), formatTime(r.CreatedAt))
	return insertError("insert provenance edge "+r.ID.String(), err)
}

func (t txn) ProvenanceEdges(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ProvenanceEdge, error) {
	return queryAll(ctx, t.tx, "list the provenance of task "+task.String(), scanEdge,
		`SELECT `+edgeColumns+` FROM provenance_edges WHERE workspace_id = ? AND task_id = ? ORDER BY output_revision, rowid`,
		ws.String(), task.String())
}

func scanEdge(row scanner) (domain.ProvenanceEdge, error) {
	var (
		id, ws, task, relation, actor, kind, createdAt               string
		field, origin, client, clientName, runRef, assignment, orgID sql.NullString
		input, output                                                int64
	)
	err := row.Scan(&id, &ws, &task, &field, &relation, &origin, &actor, &kind, &client, &clientName, &runRef,
		&input, &output, &assignment, &orgID, &createdAt)
	if err != nil {
		return domain.ProvenanceEdge{}, errx.Wrap("read a provenance edge", err)
	}
	r := domain.ProvenanceEdgeRecord{
		Field: field.String, Relation: domain.ProvenanceRelation(relation), RunRef: runRef.String,
		InputRevision: domain.Revision(input), OutputRevision: domain.Revision(output),
		Author: domain.Author{Kind: domain.ClientKind(kind), ClientName: clientName.String},
	}
	var errs []error
	r.ID, err = domain.ParseProvenanceEdgeID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.TaskID, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	r.Author.Principal, err = domain.ParsePrincipalID(actor)
	errs = append(errs, err)
	r.Author.Client, err = parseOptional(client, domain.ParseClientID)
	errs = append(errs, err)
	r.SourceOrigin, err = parseOptional(origin, domain.ParseSourceOriginID)
	errs = append(errs, err)
	if assignment.Valid {
		r.Assignment.Assignment = domain.OrganizationAssignment(assignment.String)
	}
	r.Assignment.ID, err = parseOptional(orgID, domain.ParseOrganizationID)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.ProvenanceEdge{}, corrupt("read provenance edge "+id, joined)
	}
	e, err := domain.RestoreProvenanceEdge(r)
	if err != nil {
		return domain.ProvenanceEdge{}, corrupt("read a provenance edge", err)
	}
	return e, nil
}

const overrideColumns = `workspace_id, task_id, field, actor_id, client_kind, client_id, client_name, revision, base_origin_id, created_at`

func (t txn) SaveFieldOverride(ctx context.Context, o domain.FieldOverride) error {
	r := o.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO field_overrides (`+overrideColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, task_id, field) DO UPDATE SET
		  actor_id = excluded.actor_id, client_kind = excluded.client_kind, client_id = excluded.client_id,
		  client_name = excluded.client_name, revision = excluded.revision, base_origin_id = excluded.base_origin_id,
		  created_at = excluded.created_at`,
		r.WorkspaceID.String(), r.TaskID.String(), r.Field, r.Author.Principal.String(), string(r.Author.Kind),
		nullable(r.Author.Client.String()), nullable(r.Author.ClientName), int64(r.Revision),
		nullable(r.BaseOrigin.String()), formatTime(r.At))
	if err != nil {
		return errx.Wrap("save the "+r.Field+" override of task "+r.TaskID.String(), err)
	}
	return nil
}

func (t txn) DeleteFieldOverride(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, field string) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM field_overrides WHERE workspace_id = ? AND task_id = ? AND field = ?`,
		ws.String(), task.String(), field)
	if err != nil {
		return errx.Wrap("delete the "+field+" override of task "+task.String(), err)
	}
	return nil
}

func (t txn) FieldOverrides(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.FieldOverride, error) {
	return queryAll(ctx, t.tx, "list the overrides of task "+task.String(), scanOverride,
		`SELECT `+overrideColumns+` FROM field_overrides WHERE workspace_id = ? AND task_id = ? ORDER BY field`,
		ws.String(), task.String())
}

func scanOverride(row scanner) (domain.FieldOverride, error) {
	var (
		ws, task, field, actor, kind, at string
		client, clientName, base         sql.NullString
		revision                         int64
	)
	err := row.Scan(&ws, &task, &field, &actor, &kind, &client, &clientName, &revision, &base, &at)
	if err != nil {
		return domain.FieldOverride{}, errx.Wrap("read a field override", err)
	}
	r := domain.FieldOverrideRecord{
		Field: field, Revision: domain.Revision(revision), Author: domain.Author{Kind: domain.ClientKind(kind), ClientName: clientName.String},
	}
	var errs []error
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.TaskID, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	r.Author.Principal, err = domain.ParsePrincipalID(actor)
	errs = append(errs, err)
	r.Author.Client, err = parseOptional(client, domain.ParseClientID)
	errs = append(errs, err)
	r.BaseOrigin, err = parseOptional(base, domain.ParseSourceOriginID)
	errs = append(errs, err)
	r.At, err = parseTime(at)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.FieldOverride{}, corrupt("read the "+field+" override of task "+task, joined)
	}
	o, err := domain.RestoreFieldOverride(r)
	if err != nil {
		return domain.FieldOverride{}, corrupt("read a field override", err)
	}
	return o, nil
}

const originColumns = `id, workspace_id, kind, source_ref, external_object_id, external_version, url, captured_at, scope,
       organization_id`

// EvidenceOrigins returns the source origins of the evidence in the task's
// provenance and of its links, each once, by ID.
func (t txn) EvidenceOrigins(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.SourceOrigin, error) {
	return queryAll(ctx, t.tx, "list the evidence origins of task "+task.String(), scanOrigin,
		`SELECT `+originColumns+` FROM source_origins
		  WHERE workspace_id = ? AND id IN (SELECT source_origin_id FROM provenance_edges
		                                     WHERE workspace_id = ? AND task_id = ? AND source_origin_id IS NOT NULL
		                                    UNION
		                                    SELECT source_origin_id FROM task_links
		                                     WHERE workspace_id = ? AND task_id = ? AND source_origin_id IS NOT NULL)
		  ORDER BY id`,
		ws.String(), ws.String(), task.String(), ws.String(), task.String())
}

func scanOrigin(row scanner) (domain.SourceOrigin, error) {
	var (
		id, ws, kind, ref, captured, scope string
		object, version, url, orgID        sql.NullString
	)
	err := row.Scan(&id, &ws, &kind, &ref, &object, &version, &url, &captured, &scope, &orgID)
	if err != nil {
		return domain.SourceOrigin{}, errx.Wrap("read a source origin", err)
	}
	r := domain.SourceOriginRecord{
		Kind: domain.SourceKind(kind), SourceRef: ref, ExternalObjectID: object.String, ExternalVersion: version.String,
		URL: url.String, Origin: domain.Origin{Scope: domain.OriginScope(scope)},
	}
	var errs []error
	r.ID, err = domain.ParseSourceOriginID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Origin.Organization, err = parseOptional(orgID, domain.ParseOrganizationID)
	errs = append(errs, err)
	r.CapturedAt, err = parseTime(captured)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.SourceOrigin{}, corrupt("read source origin "+id, joined)
	}
	o, err := domain.RestoreSourceOrigin(r)
	if err != nil {
		return domain.SourceOrigin{}, corrupt("read a source origin", err)
	}
	return o, nil
}

// parseOptional parses a nullable ID column; NULL is the zero ID.
func parseOptional[T any](s sql.NullString, parse func(string) (T, error)) (T, error) {
	if !s.Valid {
		var zero T
		return zero, nil
	}
	return parse(s.String)
}
