package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) SourceConnections(ctx context.Context, ws domain.WorkspaceID) ([]domain.SourceConnection, error) {
	return queryAll(ctx, t.tx, "list source connections", scanConnection,
		`SELECT `+connectionColumns+` FROM source_connections s WHERE s.workspace_id = ? ORDER BY s.id`, ws.String())
}

func (t txn) SourceProgress(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string,
) (contract.Progress, error) {
	var (
		p                         contract.Progress
		cursor                    string
		through, since, until     sql.NullString
		scanning, full, truncated int64
		pages, holes              int64
	)
	err := t.tx.QueryRowContext(ctx, `SELECT cursor, through, scanning, since, until, full_scan, generation, pages, truncated, holes,
		       expirations
		  FROM source_progress WHERE workspace_id = ? AND connection_id = ? AND resource = ?`,
		ws.String(), c.String(), resource).
		Scan(&cursor, &through, &scanning, &since, &until, &full, &p.Generation, &pages, &truncated, &holes, &p.Expirations)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Progress{}, nil
	}
	if err != nil {
		return contract.Progress{}, errx.Wrap("read the source progress of "+c.String(), err)
	}
	var errs []error
	p.Through, err = parseOptional(through, parseTime)
	errs = append(errs, err)
	p.Since, err = parseOptional(since, parseTime)
	errs = append(errs, err)
	p.Until, err = parseOptional(until, parseTime)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return contract.Progress{}, corrupt("read the source progress of "+c.String(), joined)
	}
	p.Cursor, p.Scanning, p.Full = contract.Cursor(cursor), scanning != 0, full != 0
	p.Pages, p.Summary = int(pages), contract.ScanSummary{Truncated: truncated != 0, Holes: int(holes)}
	return p, nil
}

func (t txn) SaveSourceProgress(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, p contract.Progress, at time.Time,
) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_progress (workspace_id, connection_id, resource, cursor, through,
		    scanning, since, until, full_scan, generation, pages, truncated, holes, expirations, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, connection_id, resource) DO UPDATE SET cursor = excluded.cursor, through = excluded.through,
		    scanning = excluded.scanning, since = excluded.since, until = excluded.until, full_scan = excluded.full_scan,
		    generation = excluded.generation, pages = excluded.pages, truncated = excluded.truncated, holes = excluded.holes,
		    expirations = excluded.expirations, updated_at = excluded.updated_at`,
		ws.String(), c.String(), resource, string(p.Cursor), nullableTime(p.Through), p.Scanning, nullableTime(p.Since),
		nullableTime(p.Until), p.Full, p.Generation, p.Pages, p.Summary.Truncated, p.Summary.Holes, p.Expirations,
		formatTime(at))
	return errx.Wrap("save the source progress of "+c.String(), err)
}

// evidenceColumns selects a piece of evidence.
const evidenceColumns = `id, workspace_id, connection_id, external_id, resource, revision, version, fingerprint, kind, thread,
       url, title, body, body_truncated, status, due_date, due_at, author_name, author_handle, participants, attributes,
       source_created_at, source_updated_at, state, engine, scope, organization_id, first_seen_at, observed_at, changed_at,
	   generation, content_removed_at, verified_at`

// storedParty and storedAttribute are a party and an attribute of a piece
// of evidence in its JSON columns.
type storedParty struct {
	Name   string `json:"name,omitempty"`
	Handle string `json:"handle,omitempty"`
}

type storedAttribute struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (t txn) SaveEvidence(ctx context.Context, e application.Evidence) error {
	what := "save evidence " + e.ID.String()
	parties := make([]storedParty, len(e.Participants))
	for i, p := range e.Participants {
		parties[i] = storedParty(p)
	}
	attributes := make([]storedAttribute, len(e.Attributes))
	for i, a := range e.Attributes {
		attributes[i] = storedAttribute(a)
	}
	participantsJSON, err := json.Marshal(parties)
	if err != nil {
		return errx.Wrap(what, err)
	}
	attributesJSON, err := json.Marshal(attributes)
	if err != nil {
		return errx.Wrap(what, err)
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO source_evidence (`+evidenceColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, id) DO UPDATE SET resource = excluded.resource, revision = excluded.revision,
		    version = excluded.version, fingerprint = excluded.fingerprint, kind = excluded.kind, thread = excluded.thread,
		    url = excluded.url, title = excluded.title, body = excluded.body, body_truncated = excluded.body_truncated,
		    status = excluded.status, due_date = excluded.due_date, due_at = excluded.due_at, author_name = excluded.author_name,
		    author_handle = excluded.author_handle, participants = excluded.participants, attributes = excluded.attributes,
		    source_created_at = excluded.source_created_at, source_updated_at = excluded.source_updated_at, state = excluded.state,
		    observed_at = excluded.observed_at, changed_at = excluded.changed_at, generation = excluded.generation,
		    content_removed_at = excluded.content_removed_at, verified_at = excluded.verified_at`,
		e.ID.String(), e.Workspace.String(), e.Connection.String(), e.ExternalID, e.Resource, int64(e.Revision), e.Version,
		e.Fingerprint, e.Kind, nullable(e.Thread), nullable(e.URL), e.Title, e.Body, e.BodyTruncated,
		nullable(string(e.Status)), nullable(e.DueDate), nullableTime(e.DueAt), nullable(e.Author.Name),
		nullable(e.Author.Handle), string(participantsJSON), string(attributesJSON), nullableTime(e.CreatedAt),
		formatTime(e.UpdatedAt), string(e.State), string(e.Engine), string(e.Origin.Scope),
		nullable(e.Origin.Organization.String()), formatTime(e.FirstSeenAt), formatTime(e.ObservedAt), formatTime(e.ChangedAt),
		e.Generation, nullableTime(e.ContentRemovedAt), nullableTime(e.VerifiedAt))
	return insertError(what, err)
}

func (t txn) Evidence(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID) (application.Evidence, error) {
	e, err := scanEvidence(t.tx.QueryRowContext(ctx,
		`SELECT `+evidenceColumns+` FROM source_evidence WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.Evidence{}, errx.Classify(errors.New("the evidence "+id.String()+" does not exist"),
			application.ErrNotFound)
	}
	return e, err
}

func (t txn) EvidenceOf(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID string,
) (application.Evidence, bool, error) {
	e, err := scanEvidence(t.tx.QueryRowContext(ctx,
		`SELECT `+evidenceColumns+` FROM source_evidence WHERE workspace_id = ? AND connection_id = ? AND external_id = ?`,
		ws.String(), c.String(), externalID))
	if errors.Is(err, sql.ErrNoRows) {
		return application.Evidence{}, false, nil
	}
	return e, err == nil, err
}

func (t txn) UnlistedEvidence(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, generation int64, limit int,
) ([]application.Evidence, error) {
	return queryAll(ctx, t.tx, "list unlisted evidence", scanEvidence,
		`SELECT `+evidenceColumns+` FROM source_evidence
		  WHERE workspace_id = ? AND connection_id = ? AND resource = ? AND state = 'present' AND generation <> ?
		  ORDER BY id LIMIT ?`, ws.String(), c.String(), resource, generation, limit)
}

func (t txn) ExpiredEvidence(
	ctx context.Context, ws domain.WorkspaceID, before time.Time, limit int,
) ([]application.Evidence, error) {
	return queryAll(ctx, t.tx, "list expired evidence", scanEvidence,
		`SELECT `+evidenceColumns+` FROM source_evidence e
		  WHERE workspace_id = ?1 AND content_removed_at IS NULL AND changed_at < ?2
		    AND NOT EXISTS (SELECT 1 FROM capture_proposals p
		                     WHERE p.workspace_id = e.workspace_id AND p.evidence_id = e.id AND p.state = 'pending')
		  ORDER BY id LIMIT ?3`, ws.String(), formatTime(before), limit)
}

func scanEvidence(row scanner) (application.Evidence, error) {
	var (
		e                                                                        application.Evidence
		id, ws, conn, state, engine, scope, participants, attributes, updatedAt  string
		firstSeen, observed, changed                                             string
		thread, url, status, dueDate, dueAt, authorName, authorHandle, createdAt sql.NullString
		org, removed, verified                                                   sql.NullString
		revision, truncated                                                      int64
	)
	err := row.Scan(&id, &ws, &conn, &e.ExternalID, &e.Resource, &revision, &e.Version, &e.Fingerprint, &e.Kind, &thread, &url,
		&e.Title, &e.Body, &truncated, &status, &dueDate, &dueAt, &authorName, &authorHandle, &participants, &attributes,
		&createdAt, &updatedAt, &state, &engine, &scope, &org, &firstSeen, &observed, &changed, &e.Generation, &removed, &verified)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return application.Evidence{}, err
		}
		return application.Evidence{}, errx.Wrap("read a piece of evidence", err)
	}
	e.Revision, e.BodyTruncated = domain.Revision(revision), truncated != 0
	e.Thread, e.URL, e.Status, e.DueDate = thread.String, url.String, contract.Status(status.String), dueDate.String
	e.Author = contract.Party{Name: authorName.String, Handle: authorHandle.String}
	e.State, e.Engine = application.EvidenceState(state), domain.AcquisitionEngine(engine)
	e.Origin = domain.Origin{Scope: domain.OriginScope(scope)}
	var errs []error
	e.ID, err = domain.ParseEvidenceID(id)
	errs = append(errs, err)
	e.Workspace, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	e.Connection, err = domain.ParseSourceConnectionID(conn)
	errs = append(errs, err)
	e.Origin.Organization, err = parseOptional(org, domain.ParseOrganizationID)
	errs = append(errs, err,
		scanEvidenceTimes(&e, evidenceTimes{
			dueAt: dueAt, createdAt: createdAt, removed: removed, updatedAt: updatedAt, firstSeen: firstSeen, observed: observed,
			changed: changed, verified: verified,
		}),
		scanEvidenceLists(&e, participants, attributes))
	if joined := errors.Join(errs...); joined != nil {
		return application.Evidence{}, corrupt("read evidence "+id, joined)
	}
	if err := application.CheckEvidence(e); err != nil {
		return application.Evidence{}, corrupt("read evidence "+id, err)
	}
	return e, nil
}

// evidenceTimes are the stored instants of a piece of evidence.
type evidenceTimes struct {
	dueAt, createdAt, removed, verified     sql.NullString
	updatedAt, firstSeen, observed, changed string
}

func scanEvidenceTimes(e *application.Evidence, t evidenceTimes) error {
	var (
		errs []error
		err  error
	)
	e.DueAt, err = parseOptional(t.dueAt, parseTime)
	errs = append(errs, err)
	e.CreatedAt, err = parseOptional(t.createdAt, parseTime)
	errs = append(errs, err)
	e.ContentRemovedAt, err = parseOptional(t.removed, parseTime)
	errs = append(errs, err)
	e.UpdatedAt, err = parseTime(t.updatedAt)
	errs = append(errs, err)
	e.FirstSeenAt, err = parseTime(t.firstSeen)
	errs = append(errs, err)
	e.ObservedAt, err = parseTime(t.observed)
	errs = append(errs, err)
	e.ChangedAt, err = parseTime(t.changed)
	errs = append(errs, err)
	e.VerifiedAt, err = parseOptional(t.verified, parseTime)
	errs = append(errs, err)
	return errors.Join(errs...)
}

func scanEvidenceLists(e *application.Evidence, participants, attributes string) error {
	var (
		parties []storedParty
		attrs   []storedAttribute
	)
	if err := json.Unmarshal([]byte(participants), &parties); err != nil {
		return errx.Wrap("decode the stored participants", err)
	}
	if err := json.Unmarshal([]byte(attributes), &attrs); err != nil {
		return errx.Wrap("decode the stored attributes", err)
	}
	for _, p := range parties {
		e.Participants = append(e.Participants, contract.Party(p))
	}
	for _, a := range attrs {
		e.Attributes = append(e.Attributes, contract.Attribute(a))
	}
	return nil
}

func (t txn) EvidenceVersionSeen(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string,
) (bool, error) {
	var seen bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM source_evidence_versions
		  WHERE workspace_id = ? AND connection_id = ? AND external_id = ? AND version = ?)`,
		ws.String(), c.String(), externalID, version).Scan(&seen)
	return seen, errx.Wrap("look up a seen version", err)
}

func (t txn) RecordEvidenceVersion(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string, at time.Time,
) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_evidence_versions (workspace_id, connection_id, external_id, version, seen_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, ws.String(), c.String(), externalID, version, formatTime(at))
	return errx.Wrap("record a seen version", err)
}

func (t txn) InsertSourceOrigin(ctx context.Context, o domain.SourceOrigin) error {
	r := o.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_origins (`+originColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), string(r.Kind), r.SourceRef, nullable(r.ExternalObjectID),
		nullable(r.ExternalVersion), nullable(r.URL), formatTime(r.CapturedAt), string(r.Origin.Scope),
		nullable(r.Origin.Organization.String()))
	return insertError("insert source origin "+r.ID.String(), err)
}

// proposalColumns selects a capture proposal.
const proposalColumns = `id, workspace_id, revision, kind, evidence_id, evidence_revision, state, superseded_reason, task_id,
       dedupe_key, created_at, updated_at, decided_at, decided_by`

func (t txn) InsertProposal(ctx context.Context, p domain.CaptureProposal) error {
	r := p.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO capture_proposals (`+proposalColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), string(r.Kind), r.Evidence.String(), int64(r.EvidenceRevision),
		string(r.State), nullable(string(r.Superseded)), nullable(r.Task.String()), r.DedupeKey, formatTime(r.CreatedAt),
		formatTime(r.UpdatedAt), nullableTime(r.DecidedAt), nullable(r.DecidedBy.String()))
	return insertError("insert capture proposal "+r.ID.String(), err)
}

func (t txn) UpdateProposal(ctx context.Context, p domain.CaptureProposal, expected domain.Revision) error {
	r := p.Record()
	res, err := t.tx.ExecContext(ctx, `UPDATE capture_proposals
		   SET revision = ?, evidence_revision = ?, state = ?, superseded_reason = ?, task_id = ?, updated_at = ?, decided_at = ?,
		       decided_by = ?
		 WHERE workspace_id = ? AND id = ? AND revision = ?`,
		int64(r.Revision), int64(r.EvidenceRevision), string(r.State), nullable(string(r.Superseded)), nullable(r.Task.String()),
		formatTime(r.UpdatedAt), nullableTime(r.DecidedAt), nullable(r.DecidedBy.String()),
		r.WorkspaceID.String(), r.ID.String(), int64(expected))
	return updated("capture proposal "+r.ID.String(), expected, res, err)
}

func (t txn) Proposal(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalID) (domain.CaptureProposal, error) {
	p, err := scanProposal(t.tx.QueryRowContext(ctx,
		`SELECT `+proposalColumns+` FROM capture_proposals WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CaptureProposal{}, errx.Classify(errors.New("the proposal "+id.String()+" does not exist"),
			application.ErrNotFound)
	}
	return p, err
}

func (t txn) ProposalByKey(ctx context.Context, ws domain.WorkspaceID, key string) (domain.CaptureProposal, bool, error) {
	p, err := scanProposal(t.tx.QueryRowContext(ctx,
		`SELECT `+proposalColumns+` FROM capture_proposals WHERE workspace_id = ? AND dedupe_key = ?`, ws.String(), key))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CaptureProposal{}, false, nil
	}
	return p, err == nil, err
}

func (t txn) Proposals(
	ctx context.Context, ws domain.WorkspaceID, filter application.ProposalFilter, limit int,
) ([]domain.CaptureProposal, error) {
	query := `SELECT ` + proposalColumns + ` FROM capture_proposals WHERE workspace_id = ?`
	args := []any{ws.String()}
	if !filter.Task.IsZero() {
		query += ` AND task_id = ?`
		args = append(args, filter.Task.String())
	}
	if len(filter.States) > 0 {
		query += ` AND state IN (?` + strings.Repeat(", ?", len(filter.States)-1) + `)`
		for _, st := range filter.States {
			args = append(args, string(st))
		}
	}
	if !filter.BeforeAt.IsZero() {
		query += ` AND (created_at, id) < (?, ?)`
		args = append(args, formatTime(filter.BeforeAt), filter.BeforeID.String())
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	return queryAll(ctx, t.tx, "list capture proposals", scanProposal, query, append(args, limit)...)
}

func scanProposal(row scanner) (domain.CaptureProposal, error) {
	var (
		id, ws, kind, evidence, state, key, createdAt, updatedAt string
		superseded, task, decidedAt, decidedBy                   sql.NullString
		revision, evidenceRevision                               int64
	)
	err := row.Scan(&id, &ws, &revision, &kind, &evidence, &evidenceRevision, &state, &superseded, &task, &key, &createdAt,
		&updatedAt, &decidedAt, &decidedBy)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.CaptureProposal{}, err
		}
		return domain.CaptureProposal{}, errx.Wrap("read a capture proposal", err)
	}
	r := domain.CaptureProposalRecord{
		Revision: domain.Revision(revision), Kind: domain.ProposalKind(kind), EvidenceRevision: domain.Revision(evidenceRevision),
		State: domain.ProposalState(state), Superseded: domain.SupersededReason(superseded.String), DedupeKey: key,
	}
	var errs []error
	r.ID, err = domain.ParseProposalID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Evidence, err = domain.ParseEvidenceID(evidence)
	errs = append(errs, err)
	r.Task, err = parseOptional(task, domain.ParseTaskID)
	errs = append(errs, err)
	r.DecidedBy, err = parseOptional(decidedBy, domain.ParsePrincipalID)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	r.DecidedAt, err = parseOptional(decidedAt, parseTime)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.CaptureProposal{}, corrupt("read capture proposal "+id, joined)
	}
	p, err := domain.RestoreCaptureProposal(r)
	if err != nil {
		return domain.CaptureProposal{}, corrupt("read a capture proposal", err)
	}
	return p, nil
}

// restoreCollection reads every piece of evidence, capture
// proposal, schedule, source run and dependent context item through the
// checks of the command layer and the domain.
func restoreCollection(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "evidence", `SELECT id, `+evidenceColumns+` FROM source_evidence`,
		func(row scanner) error {
			_, err := scanEvidence(row)
			return err
		})
	if err != nil {
		return err
	}
	if historyErr := restoreEvidenceRevisions(ctx, tx); historyErr != nil {
		return historyErr
	}
	err = eachRecord(ctx, tx, "capture proposal", `SELECT id, `+proposalColumns+` FROM capture_proposals`,
		func(row scanner) error {
			_, serr := scanProposal(row)
			return serr
		})
	if err != nil {
		return err
	}
	if scheduleErr := restoreSchedules(ctx, tx); scheduleErr != nil {
		return scheduleErr
	}
	if itemErr := restoreContextItems(ctx, tx); itemErr != nil {
		return itemErr
	}
	return restoreContextChanges(ctx, tx)
}
