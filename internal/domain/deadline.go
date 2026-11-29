package domain

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"
)

// Zones loads time zones by IANA name. Internal/platform/tz implements it
// over the tz database; a name the database does not hold is an error.
type Zones interface {
	Load(name string) (*time.Location, error)
}

// minInstant and maxInstant bound the instants a deadline may name: from
// 1900 on, and no later than stores with four-digit years can keep.
func minInstant() time.Time { return time.Date(1900, time.January, 1, 0, 0, 0, 0, time.UTC) }

func maxInstant() time.Time {
	return time.Date(9999, time.December, 31, 23, 59, 59, 999999000, time.UTC)
}

// MaxZoneName is the longest time zone name in bytes.
const MaxZoneName = 64

// CivilDate is a calendar date without a time zone: a day as people name
// it.
type CivilDate struct {
	Year  int
	Month time.Month
	Day   int
}

// ParseCivilDate parses a date written YYYY-MM-DD. The date must exist and
// lie from 1900-01-01 to 9999-12-31.
func ParseCivilDate(s string) (CivilDate, error) {
	if len(s) != len("2006-01-02") || s[4] != '-' || s[7] != '-' {
		return CivilDate{}, errors.New("the date must be written YYYY-MM-DD")
	}
	y, errY := digits(s[:4])
	m, errM := digits(s[5:7])
	d, errD := digits(s[8:])
	if errY != nil || errM != nil || errD != nil {
		return CivilDate{}, errors.New("the date must be written YYYY-MM-DD")
	}
	date := CivilDate{Year: y, Month: time.Month(m), Day: d}
	if !date.Valid() {
		return CivilDate{}, errors.New("the date " + s + " does not exist or is not from 1900-01-01 to 9999-12-31")
	}
	return date, nil
}

// digits parses a run of ASCII digits; unlike strconv.Atoi it refuses a
// sign.
func digits(s string) (int, error) {
	n := 0
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, errors.New("not a digit")
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

// Valid reports whether d exists and lies from 1900-01-01 to 9999-12-31.
func (d CivilDate) Valid() bool {
	if d.Year < 1900 || d.Year > 9999 {
		return false
	}
	t := time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC)
	return t.Year() == d.Year && t.Month() == d.Month && t.Day() == d.Day
}

// String returns the date as YYYY-MM-DD.
func (d CivilDate) String() string {
	pad := func(n, width int) string {
		s := strconv.Itoa(n)
		return strings.Repeat("0", max(0, width-len(s))) + s
	}
	return pad(d.Year, 4) + "-" + pad(int(d.Month), 2) + "-" + pad(d.Day, 2)
}

// IsZero reports whether d is the zero date, which no deadline names.
func (d CivilDate) IsZero() bool { return d == CivilDate{} }

// midnight returns the start of the day as a wall-clock reading.
func (d CivilDate) midnight() time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC)
}

// CheckZoneName checks the syntax of an IANA time zone name: 1 to
// [MaxZoneName] bytes of components separated by slashes, each a letter
// followed by letters, digits, '_', '-' or '+', as in America/Port-au-Prince
// or Etc/GMT+5. Names that a tz directory holds but that are not zones are
// refused: Local and localtime name whatever zone a machine has,
// posixrules is the default rule of POSIX TZ strings, Factory is a
// placeholder, and posix/, right/ and SystemV/ hold variants of the zones
// (right/ counts leap seconds, which Go would read as clock changes 27
// seconds late). The syntax says nothing about whether the tz database holds the zone; the
// Zones port checks that.
func CheckZoneName(name string) error {
	if name == "" {
		return errors.New("the time zone is empty")
	}
	if len(name) > MaxZoneName {
		return errors.New("the time zone is longer than " + strconv.Itoa(MaxZoneName) + " bytes")
	}
	if err := checkNotAZone(name); err != nil {
		return err
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || !isLetter(part[0]) {
			return errors.New("the time zone " + strconv.Quote(name) + " is not an IANA name such as Europe/Prague")
		}
		for _, c := range []byte(part) {
			if !isLetter(c) && (c < '0' || c > '9') && c != '_' && c != '-' && c != '+' {
				return errors.New("the time zone " + strconv.Quote(name) + " is not an IANA name such as Europe/Prague")
			}
		}
	}
	return nil
}

// checkNotAZone refuses the names of a tz directory that are not zones;
// see [CheckZoneName].
func checkNotAZone(name string) error {
	switch name {
	case "Local", "localtime", "posixrules", "Factory":
		return errors.New("the name " + name + " is not a time zone; name the zone, such as Europe/Prague")
	}
	if first, _, ok := strings.Cut(name, "/"); ok && (first == "posix" || first == "right" || first == "SystemV") {
		return errors.New("the time zone " + strconv.Quote(name) + " is a variant under " + first +
			"/, not an IANA name; name the zone, such as Europe/Prague")
	}
	return nil
}

func isLetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

// DeadlineKind says what a deadline names.
type DeadlineKind string

// Deadline kinds (docs/data-model.md, Deadline representation).
const (
	DeadlineNone     DeadlineKind = "none"
	DeadlineDate     DeadlineKind = "date"
	DeadlineDatetime DeadlineKind = "datetime"
)

// DeadlineKinds returns every kind.
func DeadlineKinds() []DeadlineKind {
	return []DeadlineKind{DeadlineNone, DeadlineDate, DeadlineDatetime}
}

// Deadline is a task's deadline: none, a calendar date in a time zone, or
// an instant with the zone it is shown and edited in. The zero Deadline is
// none. OverdueAt is derived and stored with it: for a date it is the first
// instant after the date's local day, for a datetime the instant itself.
type Deadline struct {
	kind      DeadlineKind
	date      CivilDate
	at        time.Time
	zone      string
	overdueAt time.Time
}

// Kind returns the kind; none for the zero Deadline.
func (d Deadline) Kind() DeadlineKind {
	if d.kind == "" {
		return DeadlineNone
	}
	return d.kind
}

// IsZero reports whether the task has no deadline.
func (d Deadline) IsZero() bool { return d == Deadline{} }

// Date returns the due date of a date deadline.
func (d Deadline) Date() CivilDate { return d.date }

// At returns the instant of a datetime deadline.
func (d Deadline) At() time.Time { return d.at }

// Zone returns the IANA time zone of a date or datetime deadline.
func (d Deadline) Zone() string { return d.zone }

// OverdueAt returns the instant the task becomes overdue, or the zero time
// for none.
func (d Deadline) OverdueAt() time.Time { return d.overdueAt }

// Reconcile derives the overdue time again from the current rules of the
// deadline's zone, loaded from zones, and returns the deadline with it and
// whether it moved. Only a date deadline depends on those rules: its day
// ends at a local midnight, which a tz database update can move. Any
// other deadline is returned as it is. A zone that no longer loads fails
// as in [DeadlineInput.Resolve].
func (d Deadline) Reconcile(zones Zones) (Deadline, bool, error) {
	if d.Kind() != DeadlineDate {
		return d, false, nil
	}
	fresh, err := DeadlineInput{Kind: DeadlineDate, Date: d.date.String(), TimeZone: d.zone}.Resolve(zones)
	if err != nil {
		return Deadline{}, false, err
	}
	if fresh.overdueAt.Equal(d.overdueAt) {
		return d, false, nil
	}
	return fresh, true, nil
}

// RestoreDeadline rebuilds a stored deadline. It checks the shape and the
// syntax of the zone name, not whether the tz database holds the zone, so
// an update of the database never makes a stored task unreadable. The
// overdue instant is kept as it was stored; [Deadline.Reconcile] derives
// it again.
func RestoreDeadline(kind DeadlineKind, date CivilDate, at time.Time, zone string, overdueAt time.Time) (Deadline, error) {
	var err error
	switch kind {
	case DeadlineNone:
		if !date.IsZero() || !at.IsZero() || zone != "" || !overdueAt.IsZero() {
			return Deadline{}, errors.New("a deadline of kind none has a date, an instant, a zone or an overdue time")
		}
		return Deadline{}, nil
	case DeadlineDate:
		err = storedDate(date, at, overdueAt)
	case DeadlineDatetime:
		err = storedDatetime(date, at, overdueAt)
	default:
		err = errors.New("unknown deadline kind " + strconv.Quote(string(kind)))
	}
	if err != nil {
		return Deadline{}, err
	}
	if err := CheckZoneName(zone); err != nil {
		return Deadline{}, err
	}
	return Deadline{kind: kind, date: date, at: optionalInstant(at), zone: zone, overdueAt: Instant(overdueAt)}, nil
}

// storedDate checks the shape of a stored date deadline.
func storedDate(date CivilDate, at, overdueAt time.Time) error {
	switch {
	case !date.Valid():
		return errors.New("the due date " + date.String() + " is not valid")
	case !at.IsZero():
		return errors.New("a date deadline has an instant")
	case !inRange(overdueAt) || !endsDay(date, overdueAt):
		return errors.New("the overdue time of a date deadline is missing or does not end its date")
	}
	return nil
}

// storedDatetime checks the shape of a stored datetime deadline.
func storedDatetime(date CivilDate, at, overdueAt time.Time) error {
	switch {
	case !date.IsZero():
		return errors.New("a datetime deadline has a date")
	case !inRange(at):
		return errors.New("the instant of a datetime deadline is missing or out of range")
	case !overdueAt.Equal(at):
		return errors.New("the overdue time of a datetime deadline is not its instant")
	}
	return nil
}

func inRange(t time.Time) bool { return !t.Before(minInstant()) && !t.After(maxInstant()) }

// endsDay reports whether t can end the day d in some zone: it is within
// [maxOffset] of the next midnight in UTC.
func endsDay(d CivilDate, t time.Time) bool {
	next := d.next().midnight()
	return !t.Before(next.Add(-maxOffset)) && !t.After(next.Add(maxOffset))
}

// DeadlineInput is a deadline as a client writes it (docs/api-and-mcp.md):
// kind none; kind date with Date and TimeZone; or kind datetime with
// TimeZone and either At, an RFC 3339 instant with an explicit offset, or
// Local, a wall-clock time YYYY-MM-DDTHH:MM[:SS] in TimeZone. The zone is
// never guessed from the machine.
type DeadlineInput struct {
	Kind     DeadlineKind
	Date     string
	At       string
	Local    string
	TimeZone string
}

// Field names of a deadline in field errors.
const (
	fieldDeadlineKind  = "deadline.kind"
	fieldDeadlineDate  = "deadline.date"
	fieldDeadlineAt    = "deadline.at"
	fieldDeadlineLocal = "deadline.local"
	fieldDeadlineZone  = "deadline.time_zone"
)

// Resolve checks the input and returns the deadline it names, loading its
// zone from zones. Every problem is reported, joined. A local time that a
// clock change repeats fails with [ReasonAmbiguousTime] and both instants as
// candidates; one that a clock change skips fails with
// [ReasonNonexistentTime] and the first instant after the gap.
func (in DeadlineInput) Resolve(zones Zones) (Deadline, error) {
	switch in.Kind {
	case DeadlineNone:
		return Deadline{}, JoinInvalid(
			absent(fieldDeadlineDate, in.Date, "a deadline of kind none has no date"),
			absent(fieldDeadlineAt, in.At, "a deadline of kind none has no instant"),
			absent(fieldDeadlineLocal, in.Local, "a deadline of kind none has no local time"),
			absent(fieldDeadlineZone, in.TimeZone, "a deadline of kind none has no time zone"),
		)
	case DeadlineDate:
		return in.resolveDate(zones)
	case DeadlineDatetime:
		return in.resolveDatetime(zones)
	case "":
		return Deadline{}, Invalid(fieldDeadlineKind, ReasonRequired, "the deadline kind is required: none, date or datetime")
	default:
		return Deadline{}, Invalid(fieldDeadlineKind, ReasonInvalidValue, "the deadline kind must be none, date or datetime")
	}
}

func absent(field, value, message string) error {
	if value == "" {
		return nil
	}
	return Invalid(field, ReasonInvalidValue, message)
}

func (in DeadlineInput) resolveDate(zones Zones) (Deadline, error) {
	date, dateErr := dueDate(in.Date)
	loc, zoneErr := loadZone(zones, in.TimeZone)
	if err := JoinInvalid(dateErr, zoneErr,
		absent(fieldDeadlineAt, in.At, "a date deadline has no instant; use the kind datetime"),
		absent(fieldDeadlineLocal, in.Local, "a date deadline has no local time; use the kind datetime"),
	); err != nil {
		return Deadline{}, err
	}
	end, err := firstAtOrAfter(date.next().midnight(), loc)
	if err != nil {
		return Deadline{}, err
	}
	overdue := Instant(end)
	if overdue.After(maxInstant()) {
		return Deadline{}, Invalid(fieldDeadlineDate, ReasonInvalidValue,
			"the date "+date.String()+" ends after 9999-12-31 UTC in "+in.TimeZone)
	}
	return Deadline{kind: DeadlineDate, date: date, zone: in.TimeZone, overdueAt: overdue}, nil
}

// dueDate parses the date of a date deadline.
func dueDate(s string) (CivilDate, error) {
	if s == "" {
		return CivilDate{}, Invalid(fieldDeadlineDate, ReasonRequired, "a date deadline needs its date, YYYY-MM-DD")
	}
	date, err := ParseCivilDate(s)
	if err != nil {
		return CivilDate{}, Invalid(fieldDeadlineDate, ReasonInvalidValue, err.Error())
	}
	return date, nil
}

func (in DeadlineInput) resolveDatetime(zones Zones) (Deadline, error) {
	loc, zoneErr := loadZone(zones, in.TimeZone)
	at, atErr := in.instant(loc)
	if err := JoinInvalid(zoneErr, atErr,
		absent(fieldDeadlineDate, in.Date, "a datetime deadline has no date; use the kind date"),
	); err != nil {
		return Deadline{}, err
	}
	return Deadline{kind: DeadlineDatetime, at: at, zone: in.TimeZone, overdueAt: at}, nil
}

// instant returns the instant of a datetime deadline, from at or from the
// local time in loc. A nil loc is a zone that did not load.
func (in DeadlineInput) instant(loc *time.Location) (time.Time, error) {
	if in.At != "" && in.Local != "" {
		return time.Time{}, Invalid(fieldDeadlineLocal, ReasonInvalidValue, "send the instant at or the local time, not both")
	}
	if in.At != "" {
		return ParseInstant(in.At)
	}
	if in.Local != "" {
		return resolveLocalInput(in.Local, in.TimeZone, loc)
	}
	return time.Time{}, Invalid(fieldDeadlineAt, ReasonRequired, "a datetime deadline needs the instant at or the local time")
}

// loadZone checks the name and loads the zone.
func loadZone(zones Zones, name string) (*time.Location, error) {
	if name == "" {
		return nil, Invalid(fieldDeadlineZone, ReasonRequired, "the time zone is required, as an IANA name such as Europe/Prague")
	}
	if err := CheckZoneName(name); err != nil {
		return nil, Invalid(fieldDeadlineZone, ReasonInvalidValue, err.Error())
	}
	if zones == nil {
		return nil, errors.New("no time zone database is configured")
	}
	loc, err := zones.Load(name)
	if err != nil {
		return nil, Invalid(fieldDeadlineZone, ReasonInvalidValue, "the time zone "+name+" is not in the tz database")
	}
	return loc, nil
}

// Layouts of a local time.
const (
	localMinutes = "2006-01-02T15:04"
	localSeconds = "2006-01-02T15:04:05"
)

// resolveLocalInput parses a wall-clock time and resolves it in the zone.
// A nil loc is a zone that did not load, whose error the caller reports;
// then it only checks the syntax.
func resolveLocalInput(s, zone string, loc *time.Location) (time.Time, error) {
	layout := localMinutes
	if len(s) == len(localSeconds) {
		layout = localSeconds
	}
	wall, err := time.Parse(layout, s)
	if err != nil {
		return time.Time{}, Invalid(fieldDeadlineLocal, ReasonInvalidValue,
			"the local time must be written YYYY-MM-DDTHH:MM or YYYY-MM-DDTHH:MM:SS")
	}
	if !(CivilDate{wall.Year(), wall.Month(), wall.Day()}).Valid() {
		return time.Time{}, Invalid(fieldDeadlineLocal, ReasonInvalidValue, "the local time must be from 1900-01-01 to 9999-12-31")
	}
	if loc == nil {
		return time.Time{}, nil
	}
	r, err := ResolveLocal(wall, loc)
	if err != nil {
		return time.Time{}, err
	}
	switch len(r.Candidates) {
	case 1:
		at := Instant(r.Candidates[0])
		if !inRange(at) {
			return time.Time{}, Invalid(fieldDeadlineLocal, ReasonInvalidValue, "the instant must be from 1900-01-01 to 9999-12-31 UTC")
		}
		return at, nil
	case 0:
		return time.Time{}, errx.Classify(&FieldError{
			Field: fieldDeadlineLocal, Reason: ReasonNonexistentTime,
			Message: s + " does not exist in " + zone + " because the clocks skip it; the next valid time is " +
				FormatInstant(r.Next),
			Candidates: []time.Time{r.Next},
		}, ErrValidation)
	default:
		return time.Time{}, errx.Classify(&FieldError{
			Field: fieldDeadlineLocal, Reason: ReasonAmbiguousTime,
			Message:    s + " happens more than once in " + zone + "; send the instant with the offset you mean",
			Candidates: r.Candidates,
		}, ErrValidation)
	}
}

// LocalResolution is what a wall-clock time names in a zone.
type LocalResolution struct {
	// Candidates are the instants whose wall clock reads the time, earliest
	// first: one when the time is exact, more when a clock change repeats
	// it, none when a clock change skips it. They are in the zone.
	Candidates []time.Time
	// Next is, for a skipped time, the first instant whose wall clock reads
	// it or later: the end of the gap.
	Next time.Time
}

// resolveWindow bounds the search around a wall-clock time. Every offset
// a zone has had since 1900 is within it.
const resolveWindow = 30 * time.Hour

// maxOffset is the largest offset from UTC any zone has had since 1900.
const maxOffset = 15 * time.Hour

// ResolveLocal returns the instants whose wall clock in loc reads wall.
// Only the date and clock of wall count; its location is ignored. It works
// from the zone's offset periods ([time.Time.ZoneBounds]) rather than
// [time.Date], which does not say which instant it picks in a gap or an
// overlap. An error means the zone's periods could not be walked; it is an
// internal failure, not invalid input.
func ResolveLocal(wall time.Time, loc *time.Location) (LocalResolution, error) {
	wall = time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC)
	var r LocalResolution
	err := eachPeriod(loc, wall, func(start, end time.Time, offset time.Duration) bool {
		if c := wall.Add(-offset); within(c, start, end) {
			r.Candidates = append(r.Candidates, c.In(loc))
		}
		return true
	})
	if err != nil {
		return LocalResolution{}, err
	}
	if len(r.Candidates) == 0 {
		next, err := firstAtOrAfter(wall, loc)
		if err != nil {
			return LocalResolution{}, err
		}
		r.Next = next.In(loc)
	}
	return r, nil
}

// firstAtOrAfter returns the first instant whose wall clock in loc reads
// wall or later. For midnight it is the start of the local day, also when a
// clock change skips midnight.
func firstAtOrAfter(wall time.Time, loc *time.Location) (time.Time, error) {
	var first time.Time
	err := eachPeriod(loc, wall, func(start, end time.Time, offset time.Duration) bool {
		switch c := wall.Add(-offset); {
		case !start.Add(offset).Before(wall):
			// The clock jumped past wall when this period began.
			first = start
		case within(c, start, end):
			first = c
		default:
			return true
		}
		return false
	})
	return first, err
}

// maxPeriods bounds the offset periods eachPeriod visits. The window around
// a wall time holds a few clock changes at most, so reaching the bound
// means the periods do not advance: a defect, reported instead of a loop
// that never ends.
const maxPeriods = 64

// eachPeriod calls fn with each period of constant offset of loc that
// overlaps the window around wall, in order, until fn returns false. A
// zero end means the period goes on forever.
func eachPeriod(loc *time.Location, wall time.Time, fn func(start, end time.Time, offset time.Duration) bool) error {
	t, stop := wall.Add(-resolveWindow), wall.Add(resolveWindow)
	for range maxPeriods {
		if !t.Before(stop) {
			return nil
		}
		local := t.In(loc)
		start, end := local.ZoneBounds()
		// After a zone's last listed transition, Go derives the bounds from
		// the zone's rule. Then a period can start before the one that
		// precedes it ended, and the last one of a leap year ends at
		// December 31 00:00 UTC, which is not after t. The offset does not
		// change at either point, so the period is cut to start at t, and
		// one that would end at or before t runs to the next year in UTC.
		if start.Before(t) {
			start = t
		}
		if !end.IsZero() && !end.After(t) {
			end = time.Date(t.UTC().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
		}
		_, offset := local.Zone()
		if !fn(start, end, time.Duration(offset)*time.Second) || end.IsZero() {
			return nil
		}
		t = end
	}
	return errors.New("the offset periods of the time zone " + loc.String() + " around " +
		wall.Format(localSeconds) + " do not advance")
}

// within reports whether t is in [start, end); a zero end is open.
func within(t, start, end time.Time) bool {
	return !t.Before(start) && (end.IsZero() || t.Before(end))
}

// next returns the day after d.
func (d CivilDate) next() CivilDate {
	t := d.midnight().AddDate(0, 0, 1)
	return CivilDate{t.Year(), t.Month(), t.Day()}
}
