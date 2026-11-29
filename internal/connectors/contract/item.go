package contract

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// NormalizerVersion is the version of the rules that normalize an item
// and compute its fingerprint. It is part of every fingerprint, so a
// fingerprint of another version is never compared with this one's.
const NormalizerVersion = 1

// Limits of an item.
const (
	// MaxBodyLength is the most code points of an item's body. A longer
	// body is cut and marked ([Item.BodyTruncated]); Taskline keeps the
	// excerpt that planning needs, not a mirror of the source.
	MaxBodyLength = domain.MaxDetailsLength
	// MaxParticipants is the most participants of an item.
	MaxParticipants = 20
	// MaxAttributes is the most attributes of an item.
	MaxAttributes = 20
	// MaxPartyNameLength and MaxHandleLength bound a party's display name
	// and handle, in code points.
	MaxPartyNameLength = 200
	MaxHandleLength    = 320
	// MaxAttributeLength is the most code points of an attribute's value.
	MaxAttributeLength = 500
)

// Status is the state of a source object as far as planning cares.
type Status string

// Statuses.
const (
	// StatusUnknown is an object whose source has no such state, or did
	// not say.
	StatusUnknown Status = ""
	// StatusOpen is an object that still asks for something.
	StatusOpen Status = "open"
	// StatusDone is an object the source closed, resolved or merged.
	StatusDone Status = "done"
)

// Party is a person or an account that an item names.
type Party struct {
	// Name is the display name, "" when the source gave none.
	Name string
	// Handle is the stable address in the source: a login, an e-mail
	// address or a member ID; "" when the source gave none.
	Handle string
}

// Attribute is one structured field of an item that the contract has no
// member for, such as the repository, a label or a priority.
type Attribute struct {
	// Name is 1 to 64 lowercase ASCII letters, digits and underscores.
	Name  string
	Value string
}

// Item is one source object in one state, as an adapter read it. Every
// member is untrusted until [Check] has normalized it.
type Item struct {
	// ExternalID is the immutable ID of the object in the source, unique
	// within the connection whatever resource shows it.
	ExternalID string
	// Version is the source's revision or event ID of this state, such
	// as an ETag or a history ID; "" when the source has none, and then
	// [Check] derives one from the fingerprint.
	Version string
	// Kind names what the object is in the provider's terms, such as
	// issue, pull_request or message.
	Kind string
	// Thread is the external ID of the conversation the object belongs
	// to; "" for none.
	Thread string
	// URL is the canonical URL of the object. It starts with one of the
	// adapter's prefixes for the source ([Adapter.URLPrefixes]).
	URL string
	// Title is one line that names the object. [Check] collapses its
	// white space and cuts it to the length of a task title.
	Title string
	// Body is the text planning needs of the object, at most
	// [MaxBodyLength] code points.
	Body string
	// BodyTruncated reports that the body is cut.
	BodyTruncated bool
	Status        Status
	// Deleted marks a tombstone: the source says the object is gone.
	// Only the ID, the version and the update time of a tombstone count.
	Deleted bool
	// DueDate is the day the object is due, as YYYY-MM-DD, and DueAt the
	// instant; at most one is set.
	DueDate string
	DueAt   time.Time
	// Author is who wrote the object; the zero Party when unknown.
	Author Party
	// Participants are the other parties the object names.
	Participants []Party
	// Attributes are further structured fields, each name once.
	Attributes []Attribute
	// CreatedAt is when the source says the object was made; zero when
	// unknown.
	CreatedAt time.Time
	// UpdatedAt is when the source says this state began. It orders the
	// states of one object, so a state that arrives late never replaces
	// a later one.
	UpdatedAt time.Time
}

// Observation is an item that passed [Check]: normalized, with a version
// and the fingerprint of its relevant content.
type Observation struct {
	Item
	// Fingerprint is the lowercase hex SHA-256 of the item's normalized
	// content that can matter to a commitment: its kind, thread, title,
	// body, status, due time, parties and attributes
	// (docs/refresh-and-reconciliation.md §4). The URL, the version and
	// the timestamps are transport metadata and not part of it, so a
	// state that differs only in them is not a material change. The
	// fingerprint of a cut body also covers the source's version, since
	// the cut text alone would hide an edit past the cut.
	Fingerprint string
}

// HoleReason says why a record is missing from a checked page.
type HoleReason string

// Hole reasons: the member of the item that broke the contract, or
// skipped for a record the adapter itself could not normalize.
const (
	HoleSkipped      HoleReason = "skipped"
	HoleExternalID   HoleReason = "external_id"
	HoleVersion      HoleReason = "version"
	HoleKind         HoleReason = "kind"
	HoleThread       HoleReason = "thread"
	HoleURL          HoleReason = "url"
	HoleTitle        HoleReason = "title"
	HoleBody         HoleReason = "body"
	HoleStatus       HoleReason = "status"
	HoleDue          HoleReason = "due"
	HoleParticipants HoleReason = "participants"
	HoleAttributes   HoleReason = "attributes"
	HoleTimestamps   HoleReason = "timestamps"
)

// HoleReasons returns every hole reason.
func HoleReasons() []HoleReason {
	return []HoleReason{
		HoleSkipped, HoleExternalID, HoleVersion, HoleKind, HoleThread, HoleURL, HoleTitle, HoleBody, HoleStatus, HoleDue,
		HoleParticipants, HoleAttributes, HoleTimestamps,
	}
}

// Hole is a record that a scan read and did not collect: a poison record
// that stays visible as missing coverage instead of passing as covered
// (docs/refresh-and-reconciliation.md §7).
type Hole struct {
	// ExternalID is the record's ID when it is a valid one, and ""
	// otherwise.
	ExternalID string
	Reason     HoleReason
}

// normalize returns the item in its normal form, or the reason it breaks
// the contract. The scope checks the item's URL.
func normalize(it Item, scope urlScope) (Item, HoleReason) {
	if !exactLine(it.ExternalID, domain.MaxExternalLength) {
		return Item{}, HoleExternalID
	}
	if it.Version != "" && !exactLine(it.Version, domain.MaxExternalLength) {
		return Item{}, HoleVersion
	}
	updated, ok := instant(it.UpdatedAt)
	if !ok || it.UpdatedAt.IsZero() {
		return Item{}, HoleTimestamps
	}
	if it.Deleted {
		// Only the identity, the version and the time of a tombstone
		// count; whatever else the adapter filled is dropped.
		return Item{ExternalID: it.ExternalID, Version: it.Version, Deleted: true, UpdatedAt: updated}, ""
	}
	created, ok := instant(it.CreatedAt)
	if !ok {
		return Item{}, HoleTimestamps
	}
	out := Item{
		ExternalID: it.ExternalID, Version: it.Version, Kind: it.Kind, Thread: it.Thread, URL: it.URL, Status: it.Status,
		CreatedAt: created, UpdatedAt: updated,
	}
	if reason := normalizeText(it, &out); reason != "" {
		return Item{}, reason
	}
	if !scope.allows(it.URL) {
		return Item{}, HoleURL
	}
	if reason := normalizeDue(it, &out); reason != "" {
		return Item{}, reason
	}
	if out.Author, ok = normalizeParty(it.Author); !ok {
		return Item{}, HoleParticipants
	}
	if out.Participants, ok = normalizeParticipants(it.Participants); !ok {
		return Item{}, HoleParticipants
	}
	if out.Attributes, ok = normalizeAttributes(it.Attributes); !ok {
		return Item{}, HoleAttributes
	}
	return out, ""
}

// normalizeText checks the kind, thread and status of it and writes its
// normalized title and body to out.
func normalizeText(it Item, out *Item) HoleReason {
	if !validName(it.Kind) {
		return HoleKind
	}
	if it.Thread != "" && !exactLine(it.Thread, domain.MaxExternalLength) {
		return HoleThread
	}
	if it.Status != StatusUnknown && it.Status != StatusOpen && it.Status != StatusDone {
		return HoleStatus
	}
	title, ok := cleanLine(it.Title, domain.MaxTitleLength)
	if !ok || title == "" {
		return HoleTitle
	}
	if _, err := domain.NormalizeTitle(title); err != nil {
		return HoleTitle
	}
	body, truncated, ok := cleanBody(it.Body)
	if !ok || domain.CheckDetails(body) != nil {
		return HoleBody
	}
	out.Title, out.Body, out.BodyTruncated = title, body, truncated || it.BodyTruncated
	return ""
}

// normalizeDue checks the due day or instant of it and writes it to out.
func normalizeDue(it Item, out *Item) HoleReason {
	due, ok := instant(it.DueAt)
	if !ok || (it.DueDate != "" && !it.DueAt.IsZero()) {
		return HoleDue
	}
	if it.DueDate != "" {
		d, err := time.Parse(time.DateOnly, it.DueDate)
		if err != nil || d.Format(time.DateOnly) != it.DueDate || d.Year() < minYear {
			return HoleDue
		}
	}
	out.DueDate, out.DueAt = it.DueDate, due
	return ""
}

// The years an instant of an item may fall in, as the store keeps them.
const (
	minYear = 1900
	maxYear = 9999
)

// instant returns t as the store keeps instants ([domain.Instant]), and
// whether it is the zero time or within the years the store keeps.
func instant(t time.Time) (time.Time, bool) {
	if t.IsZero() {
		return time.Time{}, true
	}
	t = domain.Instant(t)
	return t, t.Year() >= minYear && t.Year() <= maxYear
}

// exactLine reports whether s is a line of 1 to limit code points that
// needs no normalization: an identifier is compared byte for byte, so it
// is refused rather than trimmed.
func exactLine(s string, limit int) bool {
	n, err := domain.NormalizeLine(s, "id", limit)
	return err == nil && n == s
}

// cleanLine returns s as one line of at most limit code points: control
// characters and line separators become spaces, runs of white space
// collapse to one space, and a longer line is cut and ends with an
// ellipsis. It reports false for text that is not valid UTF-8.
func cleanLine(s string, limit int) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= limit {
		return s, true
	}
	cut := 0
	for i := range s {
		if cut == limit-1 {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…", true
		}
		cut++
	}
	return s, true
}

// cleanBody returns s as multi-line text of at most [MaxBodyLength] code
// points: every line break becomes a line feed, the other control
// characters but the tab are dropped, and white space around the text is
// trimmed. It reports whether it cut the text, and false for text that
// is not valid UTF-8.
func cleanBody(s string) (body string, truncated, ok bool) {
	if !utf8.ValidString(s) {
		return "", false, false
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimFunc(s, unicode.IsSpace)
	if utf8.RuneCountInString(s) <= MaxBodyLength {
		return s, false, true
	}
	n := 0
	for i := range s {
		if n == MaxBodyLength {
			return s[:i], true, true
		}
		n++
	}
	return s, false, true
}

// normalizeParty returns the party with its name as one line, and whether
// it is valid. The zero Party is valid: it names nobody.
func normalizeParty(p Party) (Party, bool) {
	name, ok := cleanLine(p.Name, MaxPartyNameLength)
	if !ok {
		return Party{}, false
	}
	if p.Handle != "" && !exactLine(p.Handle, MaxHandleLength) {
		return Party{}, false
	}
	return Party{Name: name, Handle: p.Handle}, true
}

// normalizeParticipants returns the parties in a fixed order, by handle
// and then name, each once, so the order a source lists them in does not
// change the fingerprint. A party that names nobody is refused.
func normalizeParticipants(in []Party) ([]Party, bool) {
	if len(in) > MaxParticipants {
		return nil, false
	}
	if len(in) == 0 {
		return nil, true
	}
	out := make([]Party, 0, len(in))
	for _, p := range in {
		n, ok := normalizeParty(p)
		if !ok || n == (Party{}) {
			return nil, false
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b Party) int { return cmp.Or(cmp.Compare(a.Handle, b.Handle), cmp.Compare(a.Name, b.Name)) })
	return slices.Compact(out), true
}

// normalizeAttributes returns the attributes by name, and false when one
// is invalid or a name is there twice.
func normalizeAttributes(in []Attribute) ([]Attribute, bool) {
	if len(in) > MaxAttributes {
		return nil, false
	}
	if len(in) == 0 {
		return nil, true
	}
	out := make([]Attribute, 0, len(in))
	for _, a := range in {
		value, ok := cleanLine(a.Value, MaxAttributeLength)
		if !ok || value == "" || !validName(a.Name) {
			return nil, false
		}
		out = append(out, Attribute{Name: a.Name, Value: value})
	}
	slices.SortFunc(out, func(a, b Attribute) int { return cmp.Compare(a.Name, b.Name) })
	for i := 1; i < len(out); i++ {
		if out[i].Name == out[i-1].Name {
			return nil, false
		}
	}
	return out, true
}

// fingerprint hashes the relevant content of a normalized item. Each
// member is written with its length, so no two items share an encoding.
func fingerprint(it Item) string {
	var b strings.Builder
	put := func(s string) {
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
	}
	put("taskline-item-v" + strconv.Itoa(NormalizerVersion))
	if it.Deleted {
		put("deleted")
		sum := sha256.Sum256([]byte(b.String()))
		return hex.EncodeToString(sum[:])
	}
	for _, s := range []string{it.Kind, it.Thread, it.Title, it.Body, string(it.Status), it.DueDate} {
		put(s)
	}
	due := ""
	if !it.DueAt.IsZero() {
		due = it.DueAt.UTC().Format(time.RFC3339Nano)
	}
	put(due)
	version := ""
	if it.BodyTruncated {
		version = it.Version
	}
	put(version)
	put(it.Author.Name)
	put(it.Author.Handle)
	put(strconv.Itoa(len(it.Participants)))
	for _, p := range it.Participants {
		put(p.Name)
		put(p.Handle)
	}
	put(strconv.Itoa(len(it.Attributes)))
	for _, a := range it.Attributes {
		put(a.Name)
		put(a.Value)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// derivedVersionPrefix starts the version [Check] gives an item whose
// source has none.
const derivedVersionPrefix = "fp-"

// observe returns the observation of a normalized item: its fingerprint,
// and a version derived from it when the source gave none. Two states with
// the same content then share a version, and [Compare] tells a return to
// an earlier state from a repeat of it by the update time.
func observe(it Item) Observation {
	fp := fingerprint(it)
	if it.Version == "" {
		it.Version = derivedVersionPrefix + fp[:32]
	}
	return Observation{Item: it, Fingerprint: fp}
}
