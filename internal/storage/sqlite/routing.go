package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// ownerPersonal is the owner column of a personal source access profile
// or source connection; an organization's has the organization ID.
const ownerPersonal = "personal"

func owner(org domain.OrganizationID) string {
	if org.IsZero() {
		return ownerPersonal
	}
	return org.String()
}

// profileColumns selects a source access profile of the alias p, with its
// capabilities as a JSON array last.
const profileColumns = `p.id, p.workspace_id, p.revision, p.engine, p.host, p.source_identity, p.organization_id,
       p.created_at, p.created_by, p.updated_at, p.updated_by,
       (SELECT json_group_array(c.capability) FROM source_access_profile_capabilities c
         WHERE c.workspace_id = p.workspace_id AND c.profile_id = p.id)`

func (t txn) InsertSourceAccessProfile(ctx context.Context, p domain.SourceAccessProfile) error {
	r := p.Record()
	what := "insert source access profile " + r.ID.String()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_access_profiles (id, workspace_id, revision, engine, host,
		    source_identity, organization_id, owner, created_at, created_by, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), string(r.Engine), r.Host, r.SourceIdentity,
		nullable(r.Organization.String()), owner(r.Organization), formatTime(r.CreatedAt), r.CreatedBy.String(),
		formatTime(r.UpdatedAt), r.UpdatedBy.String())
	if err != nil {
		return insertError(what, err)
	}
	for _, c := range r.Capabilities {
		_, err = t.tx.ExecContext(ctx,
			`INSERT INTO source_access_profile_capabilities (workspace_id, profile_id, capability) VALUES (?, ?, ?)`,
			r.WorkspaceID.String(), r.ID.String(), string(c))
		if err != nil {
			return errx.Wrap(what, err)
		}
	}
	return nil
}

func (t txn) SourceAccessProfiles(ctx context.Context, ws domain.WorkspaceID) ([]domain.SourceAccessProfile, error) {
	return queryAll(ctx, t.tx, "list source access profiles", scanProfile,
		`SELECT `+profileColumns+` FROM source_access_profiles p WHERE p.workspace_id = ? ORDER BY p.id`, ws.String())
}

func scanProfile(row scanner) (domain.SourceAccessProfile, error) {
	var (
		id, ws, engine, host, identity, createdAt, createdBy, updatedAt, updatedBy, capabilities string
		orgID                                                                                    sql.NullString
		revision                                                                                 int64
	)
	err := row.Scan(&id, &ws, &revision, &engine, &host, &identity, &orgID, &createdAt, &createdBy, &updatedAt, &updatedBy,
		&capabilities)
	if err != nil {
		return domain.SourceAccessProfile{}, errx.Wrap("read a source access profile", err)
	}
	r := domain.SourceAccessProfileRecord{
		Revision: domain.Revision(revision), Engine: domain.AcquisitionEngine(engine), Host: host, SourceIdentity: identity,
	}
	var errs []error
	r.ID, err = domain.ParseSourceAccessProfileID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Organization, err = parseOptional(orgID, domain.ParseOrganizationID)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.Capabilities, err = jsonList[domain.AcquisitionCapability](capabilities)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.SourceAccessProfile{}, corrupt("read source access profile "+id, joined)
	}
	p, err := domain.RestoreSourceAccessProfile(r)
	if err != nil {
		return domain.SourceAccessProfile{}, corrupt("read a source access profile", err)
	}
	return p, nil
}

// connectionColumns selects a source connection of the alias s, with its
// selected resources as a JSON array last.
const connectionColumns = `s.id, s.workspace_id, s.revision, s.provider, s.account, s.organization_id, s.access_profile_id,
       s.created_at, s.created_by, s.updated_at, s.updated_by,
       (SELECT json_group_array(r.resource) FROM source_connection_resources r
         WHERE r.workspace_id = s.workspace_id AND r.connection_id = s.id)`

func (t txn) InsertSourceConnection(ctx context.Context, c domain.SourceConnection) error {
	r := c.Record()
	what := "insert source connection " + r.ID.String()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_connections (id, workspace_id, revision, provider, account,
		    organization_id, owner, access_profile_id, created_at, created_by, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), r.Provider, r.Account,
		nullable(r.Organization.String()), owner(r.Organization), r.AccessProfile.String(), formatTime(r.CreatedAt),
		r.CreatedBy.String(), formatTime(r.UpdatedAt), r.UpdatedBy.String())
	if err != nil {
		return insertError(what, err)
	}
	for _, res := range r.Resources {
		_, err = t.tx.ExecContext(ctx,
			`INSERT INTO source_connection_resources (workspace_id, connection_id, resource) VALUES (?, ?, ?)`,
			r.WorkspaceID.String(), r.ID.String(), res)
		if err != nil {
			return errx.Wrap(what, err)
		}
	}
	return nil
}

func (t txn) SourceConnection(ctx context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID) (domain.SourceConnection, error) {
	c, err := scanConnection(t.tx.QueryRowContext(ctx,
		`SELECT `+connectionColumns+` FROM source_connections s WHERE s.workspace_id = ? AND s.id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SourceConnection{}, errx.Classify(errors.New("the source connection "+id.String()+" does not exist"),
			application.ErrNotFound)
	}
	return c, err
}

func scanConnection(row scanner) (domain.SourceConnection, error) {
	var (
		id, ws, provider, account, profile, createdAt, createdBy, updatedAt, updatedBy, resources string
		orgID                                                                                     sql.NullString
		revision                                                                                  int64
	)
	err := row.Scan(&id, &ws, &revision, &provider, &account, &orgID, &profile, &createdAt, &createdBy, &updatedAt,
		&updatedBy, &resources)
	if err != nil {
		return domain.SourceConnection{}, errx.Wrap("read a source connection", err)
	}
	r := domain.SourceConnectionRecord{Revision: domain.Revision(revision), Provider: provider, Account: account}
	var errs []error
	r.ID, err = domain.ParseSourceConnectionID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Organization, err = parseOptional(orgID, domain.ParseOrganizationID)
	errs = append(errs, err)
	r.AccessProfile, err = domain.ParseSourceAccessProfileID(profile)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.Resources, err = jsonList[string](resources)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.SourceConnection{}, corrupt("read source connection "+id, joined)
	}
	c, err := domain.RestoreSourceConnection(r)
	if err != nil {
		return domain.SourceConnection{}, corrupt("read a source connection", err)
	}
	return c, nil
}

// eligibilityColumns selects a credential eligibility of the alias e,
// with its models and its endpoints as JSON arrays last.
const eligibilityColumns = `e.id, e.workspace_id, e.revision, e.scope, e.organization_id, e.principal_id,
       e.created_at, e.created_by, e.updated_at, e.updated_by,
       (SELECT json_group_array(m.model) FROM credential_models m
         WHERE m.workspace_id = e.workspace_id AND m.credential_id = e.id),
       (SELECT json_group_array(p.endpoint) FROM credential_endpoints p
         WHERE p.workspace_id = e.workspace_id AND p.credential_id = e.id)`

func (t txn) InsertCredentialEligibility(ctx context.Context, c domain.CredentialEligibility) error {
	r := c.Record()
	what := "insert credential eligibility " + r.ID.String()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO credential_eligibilities (id, workspace_id, revision, scope, organization_id,
		    principal_id, created_at, created_by, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), string(r.Scope), nullable(r.Organization.String()),
		r.Principal.String(), formatTime(r.CreatedAt), r.CreatedBy.String(), formatTime(r.UpdatedAt), r.UpdatedBy.String())
	if err != nil {
		return insertError(what, err)
	}
	for _, m := range r.Models {
		_, err = t.tx.ExecContext(ctx, `INSERT INTO credential_models (workspace_id, credential_id, model) VALUES (?, ?, ?)`,
			r.WorkspaceID.String(), r.ID.String(), m)
		if err != nil {
			return errx.Wrap(what, err)
		}
	}
	for _, p := range r.Endpoints {
		_, err = t.tx.ExecContext(ctx,
			`INSERT INTO credential_endpoints (workspace_id, credential_id, endpoint) VALUES (?, ?, ?)`,
			r.WorkspaceID.String(), r.ID.String(), p)
		if err != nil {
			return errx.Wrap(what, err)
		}
	}
	return nil
}

func (t txn) CredentialEligibilities(ctx context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error) {
	return queryAll(ctx, t.tx, "list credential eligibilities", scanCredential,
		`SELECT `+eligibilityColumns+` FROM credential_eligibilities e WHERE e.workspace_id = ? ORDER BY e.id`, ws.String())
}

func scanCredential(row scanner) (domain.CredentialEligibility, error) {
	var (
		id, ws, scope, principal, createdAt, createdBy, updatedAt, updatedBy, models, endpoints string
		orgID                                                                                   sql.NullString
		revision                                                                                int64
	)
	err := row.Scan(&id, &ws, &revision, &scope, &orgID, &principal, &createdAt, &createdBy, &updatedAt, &updatedBy,
		&models, &endpoints)
	if err != nil {
		return domain.CredentialEligibility{}, errx.Wrap("read a credential eligibility", err)
	}
	r := domain.CredentialEligibilityRecord{Revision: domain.Revision(revision), Scope: domain.CredentialScope(scope)}
	var errs []error
	r.ID, err = domain.ParseCredentialID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Organization, err = parseOptional(orgID, domain.ParseOrganizationID)
	errs = append(errs, err)
	r.Principal, err = domain.ParsePrincipalID(principal)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.Models, err = jsonList[string](models)
	errs = append(errs, err)
	r.Endpoints, err = jsonList[string](endpoints)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.CredentialEligibility{}, corrupt("read credential eligibility "+id, joined)
	}
	c, err := domain.RestoreCredentialEligibility(r)
	if err != nil {
		return domain.CredentialEligibility{}, corrupt("read a credential eligibility", err)
	}
	return c, nil
}

// jsonList decodes the JSON array of strings that json_group_array built
// from the rows of a list table.
func jsonList[S ~string](s string) ([]S, error) {
	var out []S
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, errx.Wrap("decode a stored list", err)
	}
	return out, nil
}

// restoreRouting reads every source access profile, source connection
// and credential eligibility, each with its lists, and every managed
// credential with its health.
func restoreRouting(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "source access profile",
		`SELECT p.id, `+profileColumns+` FROM source_access_profiles p`, restoreProfile)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "source connection", `SELECT s.id, `+connectionColumns+` FROM source_connections s`,
		restoreConnection)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "credential eligibility",
		`SELECT e.id, `+eligibilityColumns+` FROM credential_eligibilities e`, restoreCredential)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "managed credential", `SELECT c.credential_id, `+managedColumns+managedFrom, restoreManaged)
	if err != nil {
		return err
	}
	err = eachRecord(ctx, tx, "inference run", `SELECT id, `+inferenceRunColumns+` FROM inference_runs`, restoreInferenceRun)
	if err != nil {
		return err
	}
	return eachRecord(ctx, tx, "reservation", `SELECT id, `+reservationColumns+` FROM inference_reservations`,
		restoreReservation)
}

func restoreProfile(row scanner) error {
	_, err := scanProfile(row)
	return err
}

func restoreConnection(row scanner) error {
	_, err := scanConnection(row)
	return err
}

func restoreCredential(row scanner) error {
	_, err := scanCredential(row)
	return err
}
