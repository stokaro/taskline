package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const organizationColumns = `id, workspace_id, revision, name, name_key, personal_sources_allowed, created_at, created_by, updated_at,
       updated_by`

func (t txn) Organization(ctx context.Context, ws domain.WorkspaceID, id domain.OrganizationID) (domain.Organization, error) {
	o, err := scanOrganization(t.tx.QueryRowContext(ctx,
		`SELECT `+organizationColumns+` FROM organizations WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Organization{}, errx.Classify(errors.New("the organization "+id.String()+" does not exist"), application.ErrNotFound)
	}
	return o, err
}

func (t txn) Organizations(ctx context.Context, ws domain.WorkspaceID) ([]domain.Organization, error) {
	return queryAll(ctx, t.tx, "list organizations", scanOrganization,
		`SELECT `+organizationColumns+` FROM organizations WHERE workspace_id = ?`, ws.String())
}

func (t txn) InsertOrganization(ctx context.Context, o domain.Organization) error {
	r := o.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO organizations (`+organizationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), r.Name, o.NameKey(), r.PersonalSourcesAllowed,
		formatTime(r.CreatedAt), r.CreatedBy.String(), formatTime(r.UpdatedAt), r.UpdatedBy.String())
	return insertError("insert organization "+r.ID.String(), err)
}

func (t txn) UpdateOrganization(ctx context.Context, o domain.Organization, expected domain.Revision) error {
	r := o.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE organizations SET revision = ?, name = ?, name_key = ?, personal_sources_allowed = ?, updated_at = ?,
		        updated_by = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		int64(r.Revision), r.Name, o.NameKey(), r.PersonalSourcesAllowed, formatTime(r.UpdatedAt), r.UpdatedBy.String(),
		r.WorkspaceID.String(), r.ID.String(), int64(expected))
	return updated("organization "+r.ID.String(), expected, res, err)
}

func scanOrganization(row scanner) (domain.Organization, error) {
	var (
		id, ws, name, key, createdAt, createdBy, updatedAt, updatedBy string
		revision                                                      int64
		personalSources                                               bool
	)
	if err := row.Scan(&id, &ws, &revision, &name, &key, &personalSources, &createdAt, &createdBy, &updatedAt, &updatedBy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Organization{}, err
		}
		return domain.Organization{}, errx.Wrap("read an organization", err)
	}
	r := domain.OrganizationRecord{Revision: domain.Revision(revision), Name: name, NameKey: key, PersonalSourcesAllowed: personalSources}
	var errs []error
	var err error
	r.ID, err = domain.ParseOrganizationID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.Organization{}, corrupt("read organization "+id, joined)
	}
	// The stored key is the one the name had when it was set, with the
	// Unicode tables of the build that set it; it is not computed again.
	o, err := domain.RestoreOrganization(r)
	if err != nil {
		return domain.Organization{}, corrupt("read an organization", err)
	}
	return o, nil
}

const groupColumns = `id, workspace_id, revision, parent_id, depth, parent_depth, name, name_key, sort_key, organization_id,
       created_at, created_by, updated_at, updated_by, archived_at, deleted_at, resume_note, resume_updated_at`

func (t txn) Group(ctx context.Context, ws domain.WorkspaceID, id domain.GroupID) (domain.Group, error) {
	g, err := scanGroup(t.tx.QueryRowContext(ctx, `SELECT `+groupColumns+` FROM groups WHERE workspace_id = ? AND id = ?`,
		ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Group{}, errx.Classify(errors.New("the group "+id.String()+" does not exist"), application.ErrNotFound)
	}
	return g, err
}

func (t txn) Groups(ctx context.Context, ws domain.WorkspaceID) ([]domain.Group, error) {
	return queryAll(ctx, t.tx, "list groups", scanGroup,
		`SELECT `+groupColumns+` FROM groups WHERE workspace_id = ? AND deleted_at IS NULL`, ws.String())
}

func (t txn) Subgroups(ctx context.Context, ws domain.WorkspaceID, parent domain.GroupID) ([]domain.Group, error) {
	return queryAll(ctx, t.tx, "list subgroups", scanGroup,
		`SELECT `+groupColumns+` FROM groups WHERE workspace_id = ? AND parent_id = ?`, ws.String(), parent.String())
}

// depthArgs returns the depth and parent_depth of a group: 1 and none for
// a root group, 2 and 1 for a subgroup, whose foreign key then requires a
// root group as its parent.
func depthArgs(g domain.Group) (depth int64, parentDepth sql.NullInt64) {
	if g.IsRoot() {
		return 1, sql.NullInt64{}
	}
	return 2, sql.NullInt64{Int64: 1, Valid: true}
}

func (t txn) InsertGroup(ctx context.Context, g domain.Group) error {
	r := g.Record()
	depth, parentDepth := depthArgs(g)
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO groups (`+groupColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		slices.Concat([]any{
			r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), nullable(r.ParentID.String()), depth, parentDepth,
			r.Name, g.NameKey(), string(r.SortKey), nullable(r.OrganizationID.String()),
			formatTime(r.CreatedAt), r.CreatedBy.String(), formatTime(r.UpdatedAt), r.UpdatedBy.String(),
			nullableTime(r.ArchivedAt), nullableTime(r.DeletedAt),
		}, resumeArgs(r.Resume))...)
	return insertError("insert group "+r.ID.String(), err)
}

func (t txn) UpdateGroup(ctx context.Context, g domain.Group, expected domain.Revision) error {
	r := g.Record()
	depth, parentDepth := depthArgs(g)
	res, err := t.tx.ExecContext(ctx,
		`UPDATE groups SET revision = ?, parent_id = ?, depth = ?, parent_depth = ?, name = ?, name_key = ?, sort_key = ?,
		        organization_id = ?, updated_at = ?, updated_by = ?, archived_at = ?, deleted_at = ?,
		        resume_note = ?, resume_updated_at = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		slices.Concat([]any{
			int64(r.Revision), nullable(r.ParentID.String()), depth, parentDepth, r.Name, g.NameKey(), string(r.SortKey),
			nullable(r.OrganizationID.String()), formatTime(r.UpdatedAt), r.UpdatedBy.String(),
			nullableTime(r.ArchivedAt), nullableTime(r.DeletedAt),
		}, resumeArgs(r.Resume), []any{r.WorkspaceID.String(), r.ID.String(), int64(expected)})...)
	return updated("group "+r.ID.String(), expected, res, err)
}

func scanGroup(row scanner) (domain.Group, error) {
	var (
		id, ws, name, key, sortKey                 string
		createdAt, createdBy, updatedAt, updatedBy string
		parent, org, archivedAt, deletedAt         sql.NullString
		revision                                   int64
		resume                                     storedResume
	)
	// The constraints tie depth and parent_depth to parent_id, so the
	// group does not need them.
	var depth, parentDepth any
	if err := row.Scan(&id, &ws, &revision, &parent, &depth, &parentDepth, &name, &key, &sortKey, &org,
		&createdAt, &createdBy, &updatedAt, &updatedBy, &archivedAt, &deletedAt, &resume.note, &resume.at); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Group{}, err
		}
		return domain.Group{}, errx.Wrap("read a group", err)
	}
	r := domain.GroupRecord{Revision: domain.Revision(revision), Name: name, NameKey: key, SortKey: domain.SortKey(sortKey)}
	var errs []error
	var err error
	r.ID, err = domain.ParseGroupID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	if parent.Valid {
		r.ParentID, err = domain.ParseGroupID(parent.String)
		errs = append(errs, err)
	}
	if org.Valid {
		r.OrganizationID, err = domain.ParseOrganizationID(org.String)
		errs = append(errs, err)
	}
	if archivedAt.Valid {
		r.ArchivedAt, err = parseTime(archivedAt.String)
		errs = append(errs, err)
	}
	if deletedAt.Valid {
		r.DeletedAt, err = parseTime(deletedAt.String)
		errs = append(errs, err)
	}
	r.Resume, err = resume.restore()
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.Group{}, corrupt("read group "+id, joined)
	}
	g, err := domain.RestoreGroup(r)
	if err != nil {
		return domain.Group{}, corrupt("read a group", err)
	}
	return g, nil
}

// queryAll returns every row of query read by scan; what names the query
// in an error.
func queryAll[T any](
	ctx context.Context, tx *sql.Tx, what string, scan func(scanner) (T, error), query string, args ...any,
) (out []T, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errx.Wrap(what, err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap(what, err)
	}
	return out, nil
}

// insertError classifies the error of an insert: a unique key that is
// taken is [application.ErrDuplicate].
func insertError(what string, err error) error {
	if isUniqueViolation(err) {
		return errx.Wrap(what, err, application.ErrDuplicate)
	}
	return errx.Wrap(what, err)
}

// updated checks the result of an update of the entity what at the
// expected revision: one row, or a revision conflict.
func updated(what string, expected domain.Revision, res sql.Result, err error) error {
	if err != nil {
		return errx.Wrap("update "+what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errx.Wrap("update "+what, err)
	}
	if n != 1 {
		return errx.Classify(errors.New(what+" is not at revision "+expected.String()), application.ErrRevisionConflict)
	}
	return nil
}
