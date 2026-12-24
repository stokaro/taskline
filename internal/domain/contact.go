package domain

import (
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-extras/errx"
)

// Contact limits (docs/data-model.md §6). A workspace's contact list is
// one answer of the local protocol, and the count keeps it inside a frame
// as [MaxOrganizations] does; a task's contacts and links are part of one
// task read.
const (
	MaxContacts            = 500
	MaxContactMethods      = 10
	MaxContactMethodLength = 320
	MaxContactNoteLength   = 1000
	MaxTaskContacts        = 50
)

// Wire names of the fields of a contact.
const (
	fieldDisplayName      = "display_name"
	fieldOrganizationName = "organization_name"
	fieldNote             = "note"
	fieldMethods          = "methods"
)

// ContactMethodKind says what a contact method's value is.
type ContactMethodKind string

// Contact method kinds.
const (
	ContactEmail ContactMethodKind = "email"
	ContactPhone ContactMethodKind = "phone"
	ContactURL   ContactMethodKind = "url"
)

// Valid reports whether k is one of the defined method kinds.
func (k ContactMethodKind) Valid() bool {
	return k == ContactEmail || k == ContactPhone || k == ContactURL
}

// ContactMethod is one way to reach a contact. Linking a contact to a task
// never uses it: nothing sends a message, an invite or a notification.
type ContactMethod struct {
	ID    ContactMethodID
	Kind  ContactMethodKind
	Value string
}

// ContactRecord is the full state of a contact as plain fields, used to
// store it and to restore it. An empty OrganizationName or Note means
// none.
type ContactRecord struct {
	ID          ContactID
	WorkspaceID WorkspaceID
	Revision    Revision
	DisplayName string
	// OrganizationName is free text with no routing meaning: it is not a
	// reference to an [Organization], so it never affects origins or key
	// eligibility.
	OrganizationName string
	Note             string
	Methods          []ContactMethod
	CreatedAt        time.Time
	CreatedBy        PrincipalID
	UpdatedAt        time.Time
	UpdatedBy        PrincipalID
}

// Contact is a small workspace-scoped description of a person
// (docs/data-model.md §6), not an address book entry: a display name, an
// optional organization name and note, and up to [MaxContactMethods]
// methods. No contact can log in because a method matches an account. It
// is a value: methods that change it return a new Contact.
type Contact struct{ r ContactRecord }

// NewContact is the input of [CreateContact]. Each method needs its own
// ID; the service gives one to each method that has none.
type NewContact struct {
	ID               ContactID
	WorkspaceID      WorkspaceID
	DisplayName      string
	OrganizationName string
	Note             string
	Methods          []ContactMethod
	At               time.Time
	By               PrincipalID
}

// CreateContact returns a new contact at revision 1 with its text
// normalized: the display name and the organization name as single lines
// ([NormalizeLine]), the methods by [NormalizeContactMethods].
func CreateContact(in NewContact) (Contact, error) {
	if err := requireNew(in.ID, "contact", in.WorkspaceID, in.By); err != nil {
		return Contact{}, err
	}
	r := ContactRecord{ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1}
	err := JoinInvalid(
		setLine(&r.DisplayName, Set(in.DisplayName), fieldDisplayName),
		setOptionalLine(&r.OrganizationName, in.OrganizationName, fieldOrganizationName),
		setNote(&r.Note, in.Note),
		setMethods(&r.Methods, in.Methods),
	)
	if err != nil {
		return Contact{}, err
	}
	at := Instant(in.At)
	r.CreatedAt, r.CreatedBy, r.UpdatedAt, r.UpdatedBy = at, in.By, at, in.By
	return Contact{r: r}, nil
}

func setLine(dst *string, p Patch[string], field string) error {
	v, _ := p.Value()
	s, err := NormalizeLine(v, field, MaxNameLength)
	if err != nil {
		return err
	}
	*dst = s
	return nil
}

func setOptionalLine(dst *string, s, field string) error {
	if s == "" {
		*dst = ""
		return nil
	}
	return setLine(dst, Set(s), field)
}

func setNote(dst *string, s string) error {
	if err := checkBody(fieldNote, s, MaxContactNoteLength); err != nil {
		return err
	}
	*dst = s
	return nil
}

func setMethods(dst *[]ContactMethod, in []ContactMethod) error {
	out, err := NormalizeContactMethods(in)
	if err != nil {
		return err
	}
	*dst = out
	return nil
}

// NormalizeContactMethods checks a contact's methods and returns them with
// each value trimmed: at most [MaxContactMethods], each with an ID of its
// own, a defined kind and a value of 1 to [MaxContactMethodLength] bytes
// on one line. An email has a local part and a domain around its last @;
// a phone number has digits and only the characters + - ( ) . / and space
// besides; a URL is absolute HTTP or HTTPS with a host and no user
// information.
func NormalizeContactMethods(in []ContactMethod) ([]ContactMethod, error) {
	if len(in) > MaxContactMethods {
		return nil, Invalid(fieldMethods, ReasonTooMany,
			"a contact has "+strconv.Itoa(len(in))+" methods; the limit is "+strconv.Itoa(MaxContactMethods))
	}
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]ContactMethod, 0, len(in))
	for i, m := range in {
		field := fieldMethods + "[" + strconv.Itoa(i) + "]"
		if m.ID.IsZero() {
			return nil, Invalid(field+".id", ReasonRequired, "the contact method ID is missing")
		}
		if slices.ContainsFunc(out, func(o ContactMethod) bool { return o.ID == m.ID }) {
			return nil, Invalid(field+".id", ReasonDuplicate, "two methods of the contact have the ID "+m.ID.String())
		}
		v, err := normalizeMethodValue(m.Kind, m.Value, field)
		if err != nil {
			return nil, err
		}
		out = append(out, ContactMethod{ID: m.ID, Kind: m.Kind, Value: v})
	}
	return out, nil
}

func normalizeMethodValue(kind ContactMethodKind, value, field string) (string, error) {
	if !kind.Valid() {
		return "", Invalid(field+".kind", ReasonInvalidValue, "the contact method kind must be email, phone or url")
	}
	field += ".value"
	v := strings.TrimFunc(value, unicode.IsSpace)
	if err := checkMethodText(v, field); err != nil {
		return "", err
	}
	switch kind {
	case ContactEmail:
		at := strings.LastIndexByte(v, '@')
		if at <= 0 || at == len(v)-1 || strings.ContainsFunc(v, unicode.IsSpace) {
			return "", Invalid(field, ReasonInvalidValue, "an email has a local part, an @ and a domain, with no white space")
		}
	case ContactPhone:
		if !strings.ContainsFunc(v, isASCIIDigit) || strings.ContainsFunc(v, notPhone) {
			return "", Invalid(field, ReasonInvalidValue, "a phone number has digits and only + - ( ) . / and spaces besides")
		}
	case ContactURL:
		if err := CheckWebURL(v, field); err != nil {
			return "", err
		}
	}
	return v, nil
}

func checkMethodText(v, field string) error {
	if !utf8.ValidString(v) {
		return Invalid(field, ReasonInvalidText, "the "+field+" is not valid UTF-8")
	}
	if v == "" {
		return Invalid(field, ReasonRequired, "the "+field+" is empty")
	}
	if len(v) > MaxContactMethodLength {
		return Invalid(field, ReasonTooLong,
			"the "+field+" has "+strconv.Itoa(len(v))+" bytes; the limit is "+strconv.Itoa(MaxContactMethodLength))
	}
	if strings.ContainsFunc(v, unicode.IsControl) || strings.ContainsFunc(v, isSeparator) {
		return Invalid(field, ReasonInvalidText, "the "+field+" contains a control character or a line separator")
	}
	return nil
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func notPhone(r rune) bool { return !isASCIIDigit(r) && !strings.ContainsRune("+-(). /", r) }

// secretParam reports whether a query parameter carries a credential. A
// web URL that has one is refused: the link would store the secret
// (docs/data-model.md §6). Names compare without case. The signature of a
// signed URL, such as sig or X-Amz-Signature, is not a credential: it
// grants only the request it signs.
func secretParam(name string) bool {
	switch strings.ToLower(name) {
	case "access-token", "access_token", "api_key", "apikey", "auth_token", "bearer", "client_secret", "code",
		"id_token", "jwt", "key", "oauth_token", "passwd", "password", "private_token", "refresh_token", "secret",
		"session", "token", "x-amz-security-token":
		return true
	}
	return false
}

// CheckWebURL checks a web URL as given, which the field names in its
// errors: absolute HTTP or HTTPS with a host, no white space or control
// characters, no user information, and no parameter that carries a
// credential, in the query or in the fragment, where an OAuth implicit
// grant puts its tokens. It does not rewrite the URL, so a signed URL keeps
// every parameter. The domain imports no net package, so the check reads the
// parts it needs itself (RFC 3986 §3).
func CheckWebURL(s, field string) error {
	if strings.ContainsFunc(s, unicode.IsSpace) || strings.ContainsFunc(s, unicode.IsControl) {
		return Invalid(field, ReasonInvalidValue, "the URL contains white space or a control character")
	}
	u, ok := splitWebURL(s)
	switch {
	case ok && strings.Contains(u.authority, "@"):
		return Invalid(field, ReasonInvalidValue, "the URL must not contain a user name or a password")
	case !ok || !validHostPort(u.authority):
		return Invalid(field, ReasonInvalidValue, "the URL must be an absolute http or https URL with a host")
	}
	for pair := range strings.SplitSeq(u.query, "&") {
		raw, _, _ := strings.Cut(pair, "=")
		name, ok := unescapeQuery(raw)
		if !ok || strings.Contains(pair, ";") {
			return Invalid(field, ReasonInvalidValue, "the URL has a malformed query")
		}
		if secretParam(name) {
			return secretIn(field, name)
		}
	}
	if name, ok := fragmentSecret(u.query); ok {
		return secretIn(field, name)
	}
	if name, ok := fragmentSecret(u.fragment); ok {
		return secretIn(field, name)
	}
	return nil
}

// checkReferenceURL checks a reference of any scheme written as
// scheme://authority, such as git+https://host/repo or ssh://host/repo:
// its authority holds no user information, where a token would sit, as in
// git+https://user:token@host, and its query and fragment no parameter
// that carries a credential. A reference of another form is left alone.
func checkReferenceURL(s, field string) error {
	scheme, rest, found := strings.Cut(s, "://")
	if !found || !validScheme(scheme) {
		return nil
	}
	authority, rest := cutAuthority(rest)
	if strings.Contains(authority, "@") {
		return Invalid(field, ReasonInvalidValue, "the reference must not contain a user name, a password or a token before its host")
	}
	rest, fragment, _ := strings.Cut(rest, "#")
	_, query, _ := strings.Cut(rest, "?")
	for _, part := range []string{query, fragment} {
		if name, ok := fragmentSecret(part); ok {
			return secretIn(field, name)
		}
	}
	return nil
}

// validScheme reports whether s is a URI scheme: a letter, then letters,
// digits, "+", "-" or "." (RFC 3986 §3.1).
func validScheme(s string) bool {
	if s == "" || isASCIIDigit(rune(s[0])) {
		return false
	}
	return strings.Trim(s[:1], "+-.") != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !isASCIIAlnum(r) && !strings.ContainsRune("+-.", r)
	})
}

func secretIn(field, name string) error {
	return Invalid(field, ReasonInvalidValue, "the URL carries a credential in its "+strconv.Quote(name)+" parameter")
}

// fragmentSecret returns the name of a parameter of the fragment that
// carries a credential. A fragment has no fixed syntax, so it reads every
// name=value pair between the separators that fragments use for
// parameters and routes, such as "#access_token=x&token_type=bearer",
// "#/access_token=x", "#!/callback?id_token=x" and "#/callback?id_token=x",
// and leaves other fragments alone. The query of a reference is read the
// same way.
func fragmentSecret(fragment string) (string, bool) {
	for pair := range strings.FieldsFuncSeq(fragment, func(r rune) bool { return strings.ContainsRune("&?;/!#", r) }) {
		raw, _, found := strings.Cut(pair, "=")
		if !found {
			continue
		}
		name, ok := unescapeQuery(raw)
		if !ok {
			name = raw
		}
		if secretParam(name) {
			return name, true
		}
	}
	return "", false
}

// webURLParts are the parts of an absolute http or https URL that
// [CheckWebURL] reads.
type webURLParts struct {
	authority, query, fragment string
}

// splitWebURL returns the authority, the query and the fragment of an
// absolute http or https URL, or false when s is not one or has no
// authority.
func splitWebURL(s string) (webURLParts, bool) {
	if !isWebURL(s) {
		return webURLParts{}, false
	}
	_, rest, _ := strings.Cut(s, "://")
	var u webURLParts
	u.authority, rest = cutAuthority(rest)
	rest, u.fragment, _ = strings.Cut(rest, "#")
	_, u.query, _ = strings.Cut(rest, "?")
	return u, u.authority != ""
}

// cutAuthority splits what follows the :// of a URL into its authority and
// the path, the query and the fragment after it.
func cutAuthority(s string) (authority, rest string) {
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

// isWebURL reports whether s starts with the http or the https scheme, in
// any case.
func isWebURL(s string) bool {
	scheme, _, found := strings.Cut(s, "://")
	return found && (strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https"))
}

// validHostPort reports whether an authority without user information is
// a host, a registered name or a bracketed IPv6 address, with an optional
// decimal port.
func validHostPort(a string) bool {
	if rest, ok := strings.CutPrefix(a, "["); ok {
		ip, port, closed := strings.Cut(rest, "]")
		return closed && ip != "" && strings.Trim(ip, "0123456789abcdefABCDEF:.") == "" && validPort(port)
	}
	host, _, _ := strings.Cut(a, ":")
	port := a[len(host):]
	_, escaped := unescapeQuery(host)
	return host != "" && escaped && validPort(port) && !strings.ContainsFunc(host, func(r rune) bool {
		return utf8.RuneLen(r) == 1 && !isASCIIAlnum(r) && !strings.ContainsRune("-._~%!$&'()*+,;=", r)
	})
}

// validPort reports whether p is empty, or a colon and decimal digits.
func validPort(p string) bool {
	return p == "" || p[0] == ':' && strings.Trim(p[1:], "0123456789") == ""
}

func isASCIIAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// unescapeQuery decodes a query component as a form does: a plus is a
// space and a percent sign starts two hexadecimal digits. It reports false
// for a malformed escape.
func unescapeQuery(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '+':
			b.WriteByte(' ')
		case '%':
			if i+2 >= len(s) {
				return "", false
			}
			v, err := hex.DecodeString(s[i+1 : i+3])
			if err != nil {
				return "", false
			}
			b.Write(v)
			i += 2
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), true
}

// RestoreContact rebuilds a contact from a stored record and checks the
// rules that the record alone shows, on the text as stored
// ([checkStoredLine]).
func RestoreContact(r ContactRecord) (Contact, error) {
	if err := checkStoredContact(r); err != nil {
		return Contact{}, errx.ClassifyNew("restore contact "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	r.Methods = slices.Clone(r.Methods)
	return Contact{r: r}, nil
}

func checkStoredContact(r ContactRecord) error {
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return err
	}
	if err := requireNew(r.ID, "contact", r.WorkspaceID, r.CreatedBy); err != nil {
		return err
	}
	if err := checkStoredLine(fieldDisplayName, r.DisplayName, MaxNameLength); err != nil {
		return err
	}
	if r.OrganizationName != "" {
		if err := checkStoredLine(fieldOrganizationName, r.OrganizationName, MaxNameLength); err != nil {
			return err
		}
	}
	if err := checkBody(fieldNote, r.Note, MaxContactNoteLength); err != nil {
		return err
	}
	if len(r.Methods) > MaxContactMethods {
		return errors.New("the contact has " + strconv.Itoa(len(r.Methods)) + " methods")
	}
	for _, m := range r.Methods {
		if m.ID.IsZero() || !m.Kind.Valid() {
			return errors.New("a method has no ID or an unknown kind " + strconv.Quote(string(m.Kind)))
		}
		if err := checkMethodText(m.Value, fieldMethods); err != nil {
			return err
		}
	}
	return nil
}

// ContactPatch is an edit of a contact: [Contact.Update]. The display
// name cannot be cleared. Methods, when set, replace the list.
type ContactPatch struct {
	DisplayName      Patch[string]
	OrganizationName Patch[string]
	Note             Patch[string]
	Methods          Patch[[]ContactMethod]
}

// Update returns the contact with the members of the patch set or
// cleared, and the wire names of the fields that changed
// ([Contact.ChangedFields]). A patch that changes nothing returns the
// contact as it is with no fields.
func (c Contact) Update(p ContactPatch, at time.Time, by PrincipalID) (Contact, []string, error) {
	if by.IsZero() {
		return Contact{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	next := c
	next.r.Methods = slices.Clone(c.r.Methods)
	errs := []error{}
	if p.DisplayName.Cleared() {
		errs = append(errs, Invalid(fieldDisplayName, ReasonRequired, "the display name cannot be cleared"))
	} else if !p.DisplayName.IsZero() {
		errs = append(errs, setLine(&next.r.DisplayName, p.DisplayName, fieldDisplayName))
	}
	if !p.OrganizationName.IsZero() {
		v, _ := p.OrganizationName.Value()
		errs = append(errs, setOptionalLine(&next.r.OrganizationName, v, fieldOrganizationName))
	}
	if !p.Note.IsZero() {
		v, _ := p.Note.Value()
		errs = append(errs, setNote(&next.r.Note, v))
	}
	if !p.Methods.IsZero() {
		v, _ := p.Methods.Value()
		errs = append(errs, setMethods(&next.r.Methods, v))
	}
	if err := JoinInvalid(errs...); err != nil {
		return Contact{}, nil, err
	}
	changed := c.ChangedFields(next)
	if len(changed) == 0 {
		return c, nil, nil
	}
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, changed, nil
}

// Delete returns the contact as a delete leaves it: one revision on and
// stamped with the time and the principal of the delete, so the change
// feed reports it. The store keeps nothing of a deleted contact; a read of
// it then fails as for a contact the workspace never had.
func (c Contact) Delete(at time.Time, by PrincipalID) (Contact, error) {
	if by.IsZero() {
		return Contact{}, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	next := c
	next.r.Methods = slices.Clone(c.r.Methods)
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, nil
}

// ChangedFields returns the wire names of the fields whose values differ
// between c and next; compared with the zero Contact, a new one gives its
// display name and whatever else it has. The identity, the revision and
// the stamps are left out.
func (c Contact) ChangedFields(next Contact) []string {
	var out []string
	for _, f := range [...]struct {
		name    string
		changed bool
	}{
		{fieldDisplayName, c.r.DisplayName != next.r.DisplayName},
		{fieldOrganizationName, c.r.OrganizationName != next.r.OrganizationName},
		{fieldNote, c.r.Note != next.r.Note},
		{fieldMethods, !slices.Equal(c.r.Methods, next.r.Methods)},
	} {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

// Record returns the contact's state as plain fields.
func (c Contact) Record() ContactRecord {
	r := c.r
	r.Methods = slices.Clone(c.r.Methods)
	return r
}

// ID returns the contact's identifier.
func (c Contact) ID() ContactID { return c.r.ID }

// WorkspaceID returns the workspace the contact belongs to.
func (c Contact) WorkspaceID() WorkspaceID { return c.r.WorkspaceID }

// Revision returns the contact's current revision.
func (c Contact) Revision() Revision { return c.r.Revision }

// DisplayName returns the contact's display name.
func (c Contact) DisplayName() string { return c.r.DisplayName }

// ContactRole is the part a contact plays in a task. It describes the
// task; it grants the contact no access.
type ContactRole string

// Contact roles.
const (
	RoleAssignee     ContactRole = "assignee"
	RoleRequester    ContactRole = "requester"
	RoleCollaborator ContactRole = "collaborator"
	RoleExternal     ContactRole = "external"
)

// Valid reports whether r is one of the defined roles.
func (r ContactRole) Valid() bool {
	return r == RoleAssignee || r == RoleRequester || r == RoleCollaborator || r == RoleExternal
}

// TaskContactRecord is the relation of a contact to a task as plain
// fields: its role, its place among the task's contacts and who made it.
type TaskContactRecord struct {
	ID          TaskContactID
	WorkspaceID WorkspaceID
	TaskID      TaskID
	ContactID   ContactID
	Role        ContactRole
	SortKey     SortKey
	Author      Author
	CreatedAt   time.Time
}

// TaskContact relates a contact to a task in a role. A task holds at
// most [MaxTaskContacts], in the order of their keys, and may hold one
// contact in several roles and several contacts in one role, such as two
// assignees. A contact assignment is not a member assignment, and
// relating a contact sends them nothing.
type TaskContact struct{ r TaskContactRecord }

// NewTaskContact checks a new relation of a contact to a task.
func NewTaskContact(r TaskContactRecord) (TaskContact, error) {
	if err := checkTaskContact(r); err != nil {
		return TaskContact{}, err
	}
	r.CreatedAt = Instant(r.CreatedAt)
	return TaskContact{r: r}, nil
}

// RestoreTaskContact rebuilds a stored relation of a contact to a task.
func RestoreTaskContact(r TaskContactRecord) (TaskContact, error) {
	if err := checkTaskContact(r); err != nil {
		return TaskContact{}, errx.ClassifyNew("restore task contact "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt = Instant(r.CreatedAt)
	return TaskContact{r: r}, nil
}

func checkTaskContact(r TaskContactRecord) error {
	if r.ID.IsZero() {
		return Invalid("id", ReasonRequired, "the task contact ID is missing")
	}
	if r.WorkspaceID.IsZero() || r.TaskID.IsZero() || r.ContactID.IsZero() {
		return Invalid("contact_id", ReasonRequired, "the workspace, the task or the contact is missing")
	}
	if !r.Role.Valid() {
		return Invalid("role", ReasonInvalidValue, "the role must be assignee, requester, collaborator or external")
	}
	return checkPlacedRow(r.SortKey, r.Author, r.CreatedAt)
}

// checkPlacedRow checks what every ordered row of a task has: a sort key,
// an author and a creation time.
func checkPlacedRow(key SortKey, author Author, at time.Time) error {
	if _, err := ParseSortKey(string(key)); err != nil {
		return err
	}
	if err := author.check(); err != nil {
		return Invalid("actor", ReasonInvalidValue, err.Error())
	}
	if at.IsZero() {
		return Invalid("created_at", ReasonRequired, "the creation time is missing")
	}
	return nil
}

// Record returns the relation as plain fields.
func (c TaskContact) Record() TaskContactRecord { return c.r }

// ID returns the relation's identifier.
func (c TaskContact) ID() TaskContactID { return c.r.ID }

// SortKey returns the relation's place among the task's contacts.
func (c TaskContact) SortKey() SortKey { return c.r.SortKey }

// Placed returns the relation at the new key.
func (c TaskContact) Placed(key SortKey) TaskContact {
	c.r.SortKey = key
	return c
}
