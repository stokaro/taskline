package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const contactColumns = `id, workspace_id, revision, display_name, organization_name, note, created_at, created_by, updated_at,
       updated_by`

const methodColumns = `id, workspace_id, contact_id, position, kind, value`

func (t txn) Contact(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID) (domain.Contact, error) {
	r, err := scanContactRecord(t.tx.QueryRowContext(ctx,
		`SELECT `+contactColumns+` FROM contacts WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Contact{}, noRow("contact", id.String())
	}
	if err != nil {
		return domain.Contact{}, err
	}
	methods, err := t.methods(ctx, ws, `contact_id = ?`, id.String())
	if err != nil {
		return domain.Contact{}, err
	}
	r.Methods = methods[r.ID]
	return restoreContactRecord(r)
}

func (t txn) Contacts(ctx context.Context, ws domain.WorkspaceID) ([]domain.Contact, error) {
	records, err := queryAll(ctx, t.tx, "list contacts", scanContactRecord,
		`SELECT `+contactColumns+` FROM contacts WHERE workspace_id = ?`, ws.String())
	if err != nil {
		return nil, err
	}
	methods, err := t.methods(ctx, ws, `TRUE`)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Contact, 0, len(records))
	for i := range records {
		records[i].Methods = methods[records[i].ID]
		c, err := restoreContactRecord(records[i])
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// methods returns the methods of the workspace's contacts that match the
// condition, by contact, each list in its order.
func (t txn) methods(
	ctx context.Context, ws domain.WorkspaceID, cond string, args ...any,
) (map[domain.ContactID][]domain.ContactMethod, error) {
	rows, err := queryAll(ctx, t.tx, "list contact methods", scanMethod,
		`SELECT `+methodColumns+` FROM contact_methods WHERE workspace_id = ? AND `+cond+` ORDER BY contact_id, position`,
		append([]any{ws.String()}, args...)...)
	if err != nil {
		return nil, err
	}
	out := map[domain.ContactID][]domain.ContactMethod{}
	for _, m := range rows {
		out[m.contact] = append(out[m.contact], m.method)
	}
	return out, nil
}

type storedMethod struct {
	contact domain.ContactID
	method  domain.ContactMethod
}

func scanMethod(row scanner) (storedMethod, error) {
	var (
		id, ws, contact, kind, value string
		position                     int64
	)
	if err := row.Scan(&id, &ws, &contact, &position, &kind, &value); err != nil {
		return storedMethod{}, errx.Wrap("read a contact method", err)
	}
	var (
		out  storedMethod
		errs []error
		err  error
	)
	out.method = domain.ContactMethod{Kind: domain.ContactMethodKind(kind), Value: value}
	out.method.ID, err = domain.ParseContactMethodID(id)
	errs = append(errs, err)
	out.contact, err = domain.ParseContactID(contact)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return storedMethod{}, corruptRow("contact method", id, joined)
	}
	return out, nil
}

func (t txn) InsertContact(ctx context.Context, c domain.Contact) error {
	r := c.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO contacts (`+contactColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), r.DisplayName, nullable(r.OrganizationName), nullable(r.Note),
		formatTime(r.CreatedAt), r.CreatedBy.String(), formatTime(r.UpdatedAt), r.UpdatedBy.String())
	if err != nil {
		return insertRow("contact", r.ID.String(), err)
	}
	return t.insertMethods(ctx, r)
}

func (t txn) UpdateContact(ctx context.Context, c domain.Contact, expected domain.Revision) error {
	r := c.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE contacts SET revision = ?, display_name = ?, organization_name = ?, note = ?, updated_at = ?, updated_by = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		int64(r.Revision), r.DisplayName, nullable(r.OrganizationName), nullable(r.Note), formatTime(r.UpdatedAt),
		r.UpdatedBy.String(), r.WorkspaceID.String(), r.ID.String(), int64(expected))
	if updateErr := updated("contact "+r.ID.String(), expected, res, err); updateErr != nil {
		return updateErr
	}
	_, err = t.tx.ExecContext(ctx, `DELETE FROM contact_methods WHERE workspace_id = ? AND contact_id = ?`,
		r.WorkspaceID.String(), r.ID.String())
	if err != nil {
		return wrapRow("replace the methods of contact", r.ID.String(), err)
	}
	return t.insertMethods(ctx, r)
}

func (t txn) ContactTaskCount(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID) (int, error) {
	var n int
	err := t.tx.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT task_id) FROM task_contacts WHERE workspace_id = ? AND contact_id = ?`,
		ws.String(), id.String()).Scan(&n)
	if err != nil {
		return 0, wrapRow("count the tasks of contact", id.String(), err)
	}
	return n, nil
}

func (t txn) DeleteContact(ctx context.Context, ws domain.WorkspaceID, id domain.ContactID, expected domain.Revision) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM contact_methods WHERE workspace_id = ? AND contact_id = ?`,
		ws.String(), id.String())
	if err != nil {
		return wrapRow("delete the methods of contact", id.String(), err)
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM contacts WHERE workspace_id = ? AND id = ? AND revision = ?`,
		ws.String(), id.String(), int64(expected))
	return updated("contact "+id.String(), expected, res, err)
}

func (t txn) insertMethods(ctx context.Context, r domain.ContactRecord) error {
	for i, m := range r.Methods {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO contact_methods (`+methodColumns+`) VALUES (?, ?, ?, ?, ?, ?)`,
			m.ID.String(), r.WorkspaceID.String(), r.ID.String(), i, string(m.Kind), m.Value)
		if err != nil {
			return insertError("insert method "+strconv.Itoa(i)+" of contact "+r.ID.String(), err)
		}
	}
	return nil
}

func scanContactRecord(row scanner) (domain.ContactRecord, error) {
	var (
		id, ws, name, createdAt, createdBy, updatedAt, updatedBy string
		orgName, note                                            sql.NullString
		revision                                                 int64
	)
	err := row.Scan(&id, &ws, &revision, &name, &orgName, &note, &createdAt, &createdBy, &updatedAt, &updatedBy)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ContactRecord{}, err
		}
		return domain.ContactRecord{}, errx.Wrap("read a contact", err)
	}
	r := domain.ContactRecord{
		Revision: domain.Revision(revision), DisplayName: name, OrganizationName: orgName.String, Note: note.String,
	}
	var errs []error
	r.ID, err = domain.ParseContactID(id)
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
		return domain.ContactRecord{}, corruptRow("contact", id, joined)
	}
	return r, nil
}

func restoreContactRecord(r domain.ContactRecord) (domain.Contact, error) {
	c, err := domain.RestoreContact(r)
	if err != nil {
		return domain.Contact{}, corrupt("read a contact", err)
	}
	return c, nil
}

const taskContactColumns = `id, workspace_id, task_id, contact_id, role, sort_key, actor_id, client_kind, client_id, client_name,
       created_at`

func (t txn) TaskContacts(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskContact, error) {
	return queryAll(ctx, t.tx, "list the contacts of task "+task.String(), scanTaskContact,
		`SELECT `+taskContactColumns+` FROM task_contacts WHERE workspace_id = ? AND task_id = ? ORDER BY sort_key, id`,
		ws.String(), task.String())
}

func (t txn) InsertTaskContact(ctx context.Context, c domain.TaskContact) error {
	r := c.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO task_contacts (`+taskContactColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), r.TaskID.String(), r.ContactID.String(), string(r.Role), string(r.SortKey),
		r.Author.Principal.String(), string(r.Author.Kind), nullable(r.Author.Client.String()), nullable(r.Author.ClientName),
		formatTime(r.CreatedAt))
	return insertRow("task contact", r.ID.String(), err)
}

func (t txn) PlaceTaskContact(ctx context.Context, c domain.TaskContact) error {
	r := c.Record()
	res, err := t.tx.ExecContext(ctx, `UPDATE task_contacts SET sort_key = ? WHERE workspace_id = ? AND id = ?`,
		string(r.SortKey), r.WorkspaceID.String(), r.ID.String())
	return changedRow("place task contact", r.ID.String(), res, err)
}

func (t txn) DeleteTaskContact(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskContactID) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM task_contacts WHERE workspace_id = ? AND task_id = ? AND id = ?`,
		ws.String(), task.String(), id.String())
	return changedRow("remove task contact", id.String(), res, err)
}

// oneRow checks that a statement on the entity what changed one row: none
// is [application.ErrNotFound].
func oneRow(what string, res sql.Result, err error) error {
	n, err := rowsOf(res, err)
	if err != nil {
		return errx.Wrap(what, err)
	}
	if n != 1 {
		return errx.Classify(errors.New(what+": no such row"), application.ErrNotFound)
	}
	return nil
}

// changedRow is [oneRow] for the row of an entity.
func changedRow(what, id string, res sql.Result, err error) error {
	return oneRow(what+" "+id, res, err)
}

// rowsOf returns how many rows a statement changed, or its error.
func rowsOf(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func scanTaskContact(row scanner) (domain.TaskContact, error) {
	var (
		id, ws, task, contact, role, key, actor, kind, createdAt string
		client, clientName                                       sql.NullString
	)
	err := row.Scan(&id, &ws, &task, &contact, &role, &key, &actor, &kind, &client, &clientName, &createdAt)
	if err != nil {
		return domain.TaskContact{}, errx.Wrap("read a task contact", err)
	}
	r := domain.TaskContactRecord{
		Role: domain.ContactRole(role), SortKey: domain.SortKey(key),
		Author: domain.Author{Kind: domain.ClientKind(kind), ClientName: clientName.String},
	}
	var errs []error
	r.ID, err = domain.ParseTaskContactID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.TaskID, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	r.ContactID, err = domain.ParseContactID(contact)
	errs = append(errs, err)
	r.Author.Principal, err = domain.ParsePrincipalID(actor)
	errs = append(errs, err)
	r.Author.Client, err = parseOptional(client, domain.ParseClientID)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.TaskContact{}, corruptRow("task contact", id, joined)
	}
	c, err := domain.RestoreTaskContact(r)
	if err != nil {
		return domain.TaskContact{}, corrupt("read a task contact", err)
	}
	return c, nil
}

const linkColumns = `id, workspace_id, task_id, kind, target, label, source_origin_id, sort_key, actor_id, client_kind, client_id,
       client_name, created_at, updated_at`

func (t txn) TaskLinks(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.TaskLink, error) {
	return queryAll(ctx, t.tx, "list the links of task "+task.String(), scanLink,
		`SELECT `+linkColumns+` FROM task_links WHERE workspace_id = ? AND task_id = ? ORDER BY sort_key, id`,
		ws.String(), task.String())
}

func (t txn) TasksBySourceLink(
	ctx context.Context, ws domain.WorkspaceID, target string, origin domain.Origin,
) ([]domain.TaskID, error) {
	return queryAll(ctx, t.tx, "find tasks by source link", scanSourceTaskID, `
		SELECT DISTINCT t.id FROM task_links l
		JOIN source_origins o ON o.workspace_id = l.workspace_id AND o.id = l.source_origin_id
		LEFT JOIN task_aliases a ON a.workspace_id=l.workspace_id AND a.member_id=l.task_id
 JOIN tasks t ON t.workspace_id = l.workspace_id AND t.id = COALESCE(a.canonical_id,l.task_id)
		WHERE l.workspace_id = ? AND l.kind = 'source_reference' AND l.target = ?
		  AND o.scope = ? AND o.organization_id IS ? AND t.deleted_at IS NULL AND t.archived_at IS NULL
		LIMIT 2`, ws.String(), target, string(origin.Scope), nullable(origin.Organization.String()))
}

func scanSourceTaskID(row scanner) (domain.TaskID, error) {
	var id string
	if err := row.Scan(&id); err != nil {
		return domain.TaskID{}, err
	}
	return domain.ParseTaskID(id)
}

func (t txn) InsertTaskLink(ctx context.Context, l domain.TaskLink) error {
	r := l.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO task_links (`+linkColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), r.WorkspaceID.String(), r.TaskID.String(), string(r.Kind), r.Target, nullable(r.Label),
		nullable(r.SourceOrigin.String()), string(r.SortKey), r.Author.Principal.String(), string(r.Author.Kind),
		nullable(r.Author.Client.String()), nullable(r.Author.ClientName), formatTime(r.CreatedAt), formatTime(r.UpdatedAt))
	return insertRow("task link", r.ID.String(), err)
}

func (t txn) UpdateTaskLink(ctx context.Context, l domain.TaskLink) error {
	r := l.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE task_links SET label = ?, sort_key = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`,
		nullable(r.Label), string(r.SortKey), formatTime(r.UpdatedAt), r.WorkspaceID.String(), r.ID.String())
	return changedRow("update task link", r.ID.String(), res, err)
}

func (t txn) DeleteTaskLink(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, id domain.TaskLinkID) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM task_links WHERE workspace_id = ? AND task_id = ? AND id = ?`,
		ws.String(), task.String(), id.String())
	return changedRow("remove task link", id.String(), res, err)
}

func scanLink(row scanner) (domain.TaskLink, error) {
	var (
		id, ws, task, kind, target, key, actor, clientKind, createdAt, updatedAt string
		label, origin, client, clientName                                        sql.NullString
	)
	err := row.Scan(&id, &ws, &task, &kind, &target, &label, &origin, &key, &actor, &clientKind, &client, &clientName,
		&createdAt, &updatedAt)
	if err != nil {
		return domain.TaskLink{}, errx.Wrap("read a task link", err)
	}
	r := domain.TaskLinkRecord{
		Kind: domain.LinkKind(kind), Target: target, Label: label.String, SortKey: domain.SortKey(key),
		Author: domain.Author{Kind: domain.ClientKind(clientKind), ClientName: clientName.String},
	}
	var errs []error
	r.ID, err = domain.ParseTaskLinkID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.TaskID, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	r.SourceOrigin, err = parseOptional(origin, domain.ParseSourceOriginID)
	errs = append(errs, err)
	r.Author.Principal, err = domain.ParsePrincipalID(actor)
	errs = append(errs, err)
	r.Author.Client, err = parseOptional(client, domain.ParseClientID)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.TaskLink{}, corruptRow("task link", id, joined)
	}
	l, err := domain.RestoreTaskLink(r)
	if err != nil {
		return domain.TaskLink{}, corrupt("read a task link", err)
	}
	return l, nil
}

func (t txn) SourceOrigin(ctx context.Context, ws domain.WorkspaceID, id domain.SourceOriginID) (domain.SourceOrigin, error) {
	o, err := scanOrigin(t.tx.QueryRowContext(ctx,
		`SELECT `+originColumns+` FROM source_origins WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SourceOrigin{}, noRow("source origin", id.String())
	}
	return o, err
}
