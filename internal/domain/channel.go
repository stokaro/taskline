package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/go-extras/errx"
)

type channelTag struct{}

// ChannelID identifies a notification channel. The channel's secrets are
// kept under references derived from it, and audit and provenance records
// name it as the client of what the channel did.
type ChannelID = ID[channelTag]

// ParseChannelID parses a lowercase canonical UUIDv4 string.
func ParseChannelID(s string) (ChannelID, error) { return parseID[channelTag](s) }

// ChannelIDFrom checks that u is a UUIDv4 and returns it as a channel ID.
func ChannelIDFrom(u uuid.UUID) (ChannelID, error) { return idFrom[channelTag](u) }

// ChannelKind names the adapter that carries a channel's messages. The
// channel record is the same for every kind (docs/notifications.md).
type ChannelKind string

// ChannelTelegram is a Telegram bot.
const ChannelTelegram ChannelKind = "telegram"

// ChannelKinds returns every channel kind.
func ChannelKinds() []ChannelKind { return []ChannelKind{ChannelTelegram} }

// Valid reports whether k is one of the defined kinds.
func (k ChannelKind) Valid() bool { return slices.Contains(ChannelKinds(), k) }

// ChannelDirection says what a channel is used for: capture, notification
// or both.
type ChannelDirection string

// Channel directions.
const (
	// DirectionInbound takes messages of the paired sender as tasks and
	// answers them; it never carries a notification.
	DirectionInbound ChannelDirection = "inbound"
	// DirectionOutbound carries notifications and ignores every update
	// once it is paired.
	DirectionOutbound ChannelDirection = "outbound"
	// DirectionBoth does both, and only it offers actions on a
	// notification.
	DirectionBoth ChannelDirection = "both"
)

// ChannelDirections returns every direction.
func ChannelDirections() []ChannelDirection {
	return []ChannelDirection{DirectionInbound, DirectionOutbound, DirectionBoth}
}

// Valid reports whether d is one of the defined directions.
func (d ChannelDirection) Valid() bool { return slices.Contains(ChannelDirections(), d) }

// Inbound reports whether the channel takes messages as tasks.
func (d ChannelDirection) Inbound() bool { return d == DirectionInbound || d == DirectionBoth }

// Outbound reports whether the channel carries notifications.
func (d ChannelDirection) Outbound() bool { return d == DirectionOutbound || d == DirectionBoth }

// TwoWay reports whether a notification may carry actions: the channel
// sends it and takes the answer.
func (d ChannelDirection) TwoWay() bool { return d == DirectionBoth }

// ContentLevel says how much of a task a message through a channel shows.
type ContentLevel string

// Content levels, from the most to the least text.
const (
	// ContentFull shows the title, the excerpt and, where a message has
	// room for them, the details.
	ContentFull ContentLevel = "full"
	// ContentTitle shows the title only.
	ContentTitle ContentLevel = "title"
	// ContentGeneric shows no text of any task: a message only says that
	// something needs attention.
	ContentGeneric ContentLevel = "generic"
)

// ContentLevels returns every content level.
func ContentLevels() []ContentLevel { return []ContentLevel{ContentFull, ContentTitle, ContentGeneric} }

// Valid reports whether l is one of the defined levels.
func (l ContentLevel) Valid() bool { return slices.Contains(ContentLevels(), l) }

// AudienceKind names the three organization policies of a channel.
type AudienceKind string

// Audience kinds.
const (
	// AudiencePersonal carries personal tasks only. It is the default.
	AudiencePersonal AudienceKind = "personal"
	// AudienceOrganizations carries the tasks of the organizations it
	// names, and personal tasks too when it says so.
	AudienceOrganizations AudienceKind = "organizations"
	// AudienceBound binds the channel to one organization: it carries
	// that organization's tasks only, and a task captured through it takes
	// that organization.
	AudienceBound AudienceKind = "bound"
)

// AudienceKinds returns every audience kind.
func AudienceKinds() []AudienceKind {
	return []AudienceKind{AudiencePersonal, AudienceOrganizations, AudienceBound}
}

// MaxChannelOrganizations is the most organizations a channel names.
const MaxChannelOrganizations = 50

// Wire names of the members of a channel.
const (
	fieldChannelName     = "name"
	fieldChannelAudience = "audience"
	fieldChannelOrgs     = "audience.organizations"
	fieldChannelQuiet    = "quiet_hours"
	fieldChannelZone     = "time_zone"
	fieldChannelGrace    = "grace_seconds"
)

// ChannelAudience is the organization policy of a channel: whose tasks may
// leave through it, and whose a task captured through it is
// (docs/security-and-policy.md §1). The zero value is not an audience;
// [PersonalAudience] is the default.
type ChannelAudience struct {
	Kind AudienceKind
	// Personal says, for [AudienceOrganizations], that personal tasks
	// leave too. It is false for the other kinds, which need no flag.
	Personal bool
	// Organizations are the organizations the channel names, by ID,
	// each once: one or more for [AudienceOrganizations], exactly one for
	// [AudienceBound] and none for [AudiencePersonal].
	Organizations []OrganizationID
}

// PersonalAudience is the audience of a new channel: personal tasks only.
func PersonalAudience() ChannelAudience { return ChannelAudience{Kind: AudiencePersonal} }

// BoundAudience binds a channel to the organization.
func BoundAudience(id OrganizationID) ChannelAudience {
	return ChannelAudience{Kind: AudienceBound, Organizations: []OrganizationID{id}}
}

// normalize returns the audience with its organizations in ID order, or
// the rule it breaks.
func (a ChannelAudience) normalize() (ChannelAudience, error) {
	orgs := slices.Clone(a.Organizations)
	slices.SortFunc(orgs, compareIDs[orgTag])
	if slices.ContainsFunc(orgs, OrganizationID.IsZero) {
		return ChannelAudience{}, Invalid(fieldChannelOrgs, ReasonInvalidID, "an organization ID is missing")
	}
	if len(slices.Compact(slices.Clone(orgs))) != len(orgs) {
		return ChannelAudience{}, Invalid(fieldChannelOrgs, ReasonDuplicate, "the audience names an organization twice")
	}
	out := ChannelAudience{Kind: a.Kind, Personal: a.Personal, Organizations: orgs}
	if len(orgs) == 0 {
		out.Organizations = nil
	}
	if msg := out.broken(); msg != "" {
		field := fieldChannelOrgs
		if !slices.Contains(AudienceKinds(), a.Kind) {
			field = fieldChannelAudience
		}
		return ChannelAudience{}, Invalid(field, ReasonInvalidValue, msg)
	}
	return out, nil
}

// broken says what is wrong with the audience's kind, flag and number of
// organizations, or "".
func (a ChannelAudience) broken() string {
	n := len(a.Organizations)
	switch a.Kind {
	case AudiencePersonal:
		if n != 0 || a.Personal {
			return "a personal audience names no organization and needs no personal flag"
		}
	case AudienceOrganizations:
		if n < 1 || n > MaxChannelOrganizations {
			return "an audience of organizations names 1 to " + strconv.Itoa(MaxChannelOrganizations) + " of them"
		}
	case AudienceBound:
		if n != 1 || a.Personal {
			return "a bound channel names exactly one organization and carries no personal task"
		}
	default:
		return "the audience must be personal, organizations or bound, not " + strconv.Quote(string(a.Kind))
	}
	return ""
}

// Allows reports whether content of the origin may leave through a channel
// with this audience: personal content through a personal audience or one
// of organizations that includes personal tasks, an organization's
// content only when the audience names that organization, and content of
// unknown origin never.
func (a ChannelAudience) Allows(o Origin) bool {
	switch o.Scope {
	case OriginPersonal:
		return a.Kind == AudiencePersonal || a.Kind == AudienceOrganizations && a.Personal
	case OriginOrganization:
		return a.Kind != AudiencePersonal && slices.Contains(a.Organizations, o.Organization)
	case OriginUnknown:
		return false
	}
	return false
}

// Carries reports whether a task with these origins may leave through a
// channel with this audience: its current effective organization, or
// personal for none, must be allowed, and so must every origin of its
// content. Both are checked on their own, as for an organization key
// ([NoteOrigins.OrganizationKeyEligible]): a task captured from one
// organization and assigned to another needs a channel that allows both.
// A task without any attributed content is not carried.
func (a ChannelAudience) Carries(n NoteOrigins) bool {
	origins := n.Origins.Origins()
	if len(origins) == 0 || !a.Allows(TypedOrigin(n.Effective)) {
		return false
	}
	for _, o := range origins {
		if !a.Allows(o) {
			return false
		}
	}
	return true
}

// Captured is the organization assignment of a task captured through a
// channel with this audience: the organization of a bound channel, set
// explicitly, and otherwise the inherited one, which is personal for a
// task in Inbox.
func (a ChannelAudience) Captured() TaskOrganization {
	if a.Kind == AudienceBound && len(a.Organizations) == 1 {
		return TaskOrganization{Assignment: AssignmentExplicit, ID: a.Organizations[0]}
	}
	return Inherited()
}

// Equal reports whether both audiences allow the same.
func (a ChannelAudience) Equal(b ChannelAudience) bool {
	return a.Kind == b.Kind && a.Personal == b.Personal && slices.Equal(a.Organizations, b.Organizations)
}

func compareIDs[K any](a, b ID[K]) int {
	return slices.Compare(a.u[:], b.u[:])
}

// DayMinute is a wall-clock time of day in whole minutes after midnight,
// from 0 to 1439.
type DayMinute int

const minutesPerDay = 24 * 60

// ParseDayMinute parses a time of day written HH:MM on a 24-hour clock.
func ParseDayMinute(s string) (DayMinute, error) {
	if len(s) != 5 || s[2] != ':' || !isDigit(s[0]) || !isDigit(s[1]) || !isDigit(s[3]) || !isDigit(s[4]) {
		return 0, errors.New("a time of day is written HH:MM, such as 22:30")
	}
	h, m := int(s[0]-'0')*10+int(s[1]-'0'), int(s[3]-'0')*10+int(s[4]-'0')
	if h > 23 || m > 59 {
		return 0, errors.New("a time of day is from 00:00 to 23:59")
	}
	return DayMinute(h*60 + m), nil
}

// Valid reports whether m is a minute of a day.
func (m DayMinute) Valid() bool { return m >= 0 && m < minutesPerDay }

// String returns the time of day written HH:MM.
func (m DayMinute) String() string {
	two := func(n int) string {
		if n < 10 {
			return "0" + strconv.Itoa(n)
		}
		return strconv.Itoa(n)
	}
	return two(int(m)/60) + ":" + two(int(m)%60)
}

// QuietHours is a daily window of wall-clock time during which a channel
// holds its notifications: from Start up to, not including, End, in the
// channel's time zone. A window whose start is after its end runs over
// midnight. The zero value is no quiet hours; a window of no length is
// refused, so the zero value never names one.
type QuietHours struct {
	Start, End DayMinute
}

// IsZero reports whether the channel has no quiet hours.
func (q QuietHours) IsZero() bool { return q == QuietHours{} }

// check refuses a window with a time that is no minute of a day, or one
// without a length.
func (q QuietHours) check() error {
	if !q.Start.Valid() || !q.End.Valid() {
		return Invalid(fieldChannelQuiet, ReasonInvalidValue, "quiet hours start and end at a time of day from 00:00 to 23:59")
	}
	if q.Start == q.End {
		return Invalid(fieldChannelQuiet, ReasonInvalidValue, "quiet hours need a start and an end that differ; leave them out for none")
	}
	return nil
}

// covers reports whether the wall-clock minute m lies in the window.
func (q QuietHours) covers(m DayMinute) bool {
	sinceStart := func(t DayMinute) DayMinute { return (t - q.Start + minutesPerDay) % minutesPerDay }
	return sinceStart(m) < sinceStart(q.End)
}

// Quiet reports whether the wall clock of loc at the instant lies in the
// window.
func (q QuietHours) Quiet(at time.Time, loc *time.Location) bool {
	if q.IsZero() {
		return false
	}
	local := at.In(loc)
	return q.covers(DayMinute(local.Hour()*60 + local.Minute()))
}

// maxQuietChanges bounds the clock changes [QuietHours.Until] walks over.
// A stretch of quiet hours is shorter than a day, and no zone changes its
// clock that often.
const maxQuietChanges = 4

// Until returns, for an instant in the window, the first instant after it
// at which the window is over: the wall clock of loc reads End, or a clock
// change moved it out of the window before that. It reports false, and no
// time, for an instant outside the window. The wall clock decides: when a
// clock change repeats an hour of the window, the repeated hour is quiet
// too, and when it skips the end, the window ends with the change.
func (q QuietHours) Until(at time.Time, loc *time.Location) (time.Time, bool) {
	if !q.Quiet(at, loc) {
		return time.Time{}, false
	}
	t := at
	for range maxQuietChanges {
		local := t.In(loc)
		wall := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(),
			local.Nanosecond(), time.UTC)
		end := time.Date(local.Year(), local.Month(), local.Day(), int(q.End)/60, int(q.End)%60, 0, 0, time.UTC)
		if !end.After(wall) {
			end = end.AddDate(0, 0, 1)
		}
		// Within one period of constant offset the wall clock runs with
		// the instants, so it reads End after the distance between them.
		candidate := t.Add(end.Sub(wall))
		_, change := local.ZoneBounds()
		if change.IsZero() || !change.After(t) || candidate.Before(change) {
			return candidate, true
		}
		if t = change; !q.Quiet(t, loc) {
			return t, true
		}
	}
	return t, true
}

// MaxChannelGrace is the longest a channel waits after an alert before it
// sends its notification.
const MaxChannelGrace = 24 * time.Hour

// DefaultChannelGrace is the grace of a new channel: the native alert
// comes first, and the channel follows when the occurrence is still open.
const DefaultChannelGrace = 5 * time.Minute

// ChannelName is the name a person gives a channel, such as work-bot. It
// follows the rule of an MCP client name ([ParseClientName]), since audit
// and provenance records name the channel as the client of what it did.
type ChannelName struct{ s string }

// ParseChannelName checks the naming rule: 1 to [MaxClientNameLength]
// lowercase ASCII letters, digits and hyphens, with a letter or a digit
// first and last.
func ParseChannelName(s string) (ChannelName, error) {
	if s == "" {
		return ChannelName{}, Invalid(fieldChannelName, ReasonRequired, "the channel name is empty")
	}
	if len(s) > MaxClientNameLength {
		return ChannelName{}, Invalid(fieldChannelName, ReasonTooLong,
			"a channel name has at most "+strconv.Itoa(MaxClientNameLength)+" characters")
	}
	if !validClientName(s) {
		return ChannelName{}, Invalid(fieldChannelName, ReasonInvalidValue,
			"a channel name uses lowercase letters a-z, digits and hyphens, and begins and ends with a letter or digit")
	}
	return ChannelName{s: s}, nil
}

// String returns the name, or "" for the zero name.
func (n ChannelName) String() string { return n.s }

// IsZero reports whether n is the zero name.
func (n ChannelName) IsZero() bool { return n.s == "" }

// ChannelRecord is the settings of a channel as plain fields, used to
// store it and to restore it. What the channel learns while it runs, its
// pairing, its update offset and its health, is its [ChannelState], which
// changes without a revision.
type ChannelRecord struct {
	Digest      DigestCadence
	ID          ChannelID
	WorkspaceID WorkspaceID
	Revision    Revision
	Name        ChannelName
	Kind        ChannelKind
	Direction   ChannelDirection
	// Paused is the owner's manual stop: a paused channel neither sends
	// nor takes updates, whatever its health.
	Paused  bool
	Content ContentLevel
	// MinUrgency is the least urgency of a task whose reminders the
	// channel carries.
	MinUrgency Urgency
	// Grace is how long the channel waits after an alert before it sends
	// its notification, in whole seconds, so that the native alert comes
	// first and an occurrence acted on in the meantime is not sent.
	Grace time.Duration
	Quiet QuietHours
	// TimeZone is the IANA zone of the quiet hours and of the snooze
	// choices a message offers. It is required with quiet hours.
	TimeZone string
	Audience ChannelAudience
	// Owner is the principal the channel belongs to: it carries only that
	// principal's reminders, and a task captured through it is that
	// principal's.
	Owner     PrincipalID
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdatedBy PrincipalID
}

// Channel is a notification channel: a record apart from its adapter, with
// a direction, a content level, an urgency threshold, quiet hours and an
// organization policy (docs/notifications.md). Several channels of one
// kind coexist. It is a value: methods that change it return a new
// Channel.
type Channel struct{ r ChannelRecord }

// NewChannel is the input of [CreateChannel]. The zero value of a setting
// takes its default: both directions, the title, urgent tasks, the
// default grace, no quiet hours and a personal audience.
type NewChannel struct {
	Digest      DigestCadence
	ID          ChannelID
	WorkspaceID WorkspaceID
	Name        string
	Kind        ChannelKind
	Direction   ChannelDirection
	Content     ContentLevel
	MinUrgency  Urgency
	// Grace is the grace when it is set, also to none; left out, it is
	// [DefaultChannelGrace].
	Grace    Patch[time.Duration]
	Quiet    QuietHours
	TimeZone string
	Audience ChannelAudience
	At       time.Time
	By       PrincipalID
}

// CreateChannel returns a new channel at revision 1, not paused. It
// reports every invalid member at once. The zone is checked to be in the
// database of zones; the organizations of the audience are the caller's
// to check, since only the store knows them.
func CreateChannel(in NewChannel, zones Zones) (Channel, error) {
	if err := requireNew(in.ID, "channel", in.WorkspaceID, in.By); err != nil {
		return Channel{}, err
	}
	name, nameErr := ParseChannelName(in.Name)
	at := Instant(in.At)
	r := ChannelRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Name: name, Kind: in.Kind,
		Direction: defaulted(in.Direction, DirectionBoth), Content: defaulted(in.Content, ContentTitle),
		Digest:     in.Digest,
		MinUrgency: defaulted(in.MinUrgency, UrgencyUrgent), Grace: DefaultChannelGrace, Quiet: in.Quiet,
		TimeZone: in.TimeZone, Audience: in.Audience, Owner: in.By, CreatedAt: at, UpdatedAt: at, UpdatedBy: in.By,
	}
	if grace, ok := in.Grace.Value(); ok {
		r.Grace = grace
	}
	if r.Audience.Kind == "" {
		r.Audience = PersonalAudience()
	}
	audience, audienceErr := r.Audience.normalize()
	r.Audience = audience
	if err := JoinInvalid(nameErr, audienceErr, checkChannelSettings(r, zones)); err != nil {
		return Channel{}, err
	}
	return Channel{r: r}, nil
}

func defaulted[T comparable](v, fallback T) T {
	var zero T
	if v == zero {
		return fallback
	}
	return v
}

// checkChannelSettings checks the members of r that a person chooses from
// a list or a range, and reports every invalid one.
func checkChannelSettings(r ChannelRecord, zones Zones) error {
	var errs []error
	enum := func(ok bool, field, what, value string) {
		if !ok {
			errs = append(errs, Invalid(field, ReasonInvalidValue, "unknown "+what+" "+strconv.Quote(value)))
		}
	}
	enum(r.Kind.Valid(), "kind", "channel kind", string(r.Kind))
	enum(r.Direction.Valid(), "direction", "direction", string(r.Direction))
	enum(r.Content.Valid(), "content_level", "content level", string(r.Content))
	enum(r.Digest.Valid(), digestField, "digest cadence", string(r.Digest))
	enum(r.MinUrgency.Valid(), "min_urgency", "urgency", string(r.MinUrgency))
	if r.Grace < 0 || r.Grace > MaxChannelGrace || r.Grace%time.Second != 0 {
		errs = append(errs, Invalid(fieldChannelGrace, ReasonInvalidValue,
			"the grace is a whole number of seconds from 0 to "+strconv.Itoa(int(MaxChannelGrace/time.Second))))
	}
	if !r.Quiet.IsZero() {
		errs = append(errs, r.Quiet.check())
		if r.TimeZone == "" {
			errs = append(errs, Invalid(fieldChannelZone, ReasonRequired, "quiet hours need the time zone they are in"))
		}
	}
	if r.TimeZone != "" {
		errs = append(errs, checkChannelZone(r.TimeZone, zones))
	}
	return JoinInvalid(errs...)
}

// checkChannelZone checks that the zone is an IANA name the database
// holds. A missing database is an error of the core, not of the input.
func checkChannelZone(name string, zones Zones) error {
	if err := CheckZoneName(name); err != nil {
		return Invalid(fieldChannelZone, ReasonInvalidValue, err.Error())
	}
	if zones == nil {
		return errors.New("no time zone database is configured")
	}
	if _, err := zones.Load(name); err != nil {
		return Invalid(fieldChannelZone, ReasonInvalidValue, "the time zone "+name+" is not in the tz database")
	}
	return nil
}

// RestoreChannel rebuilds a channel from a stored record and checks the
// rules that the record alone shows. The zone was checked against the
// database when it was set and is checked only by its shape here, so a
// database that dropped a zone does not make the channel unreadable.
func RestoreChannel(r ChannelRecord) (Channel, error) {
	fail := func(err error) (Channel, error) {
		return Channel{}, errx.ClassifyNew("restore channel "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return fail(err)
	}
	if err := requireNew(r.ID, "channel", r.WorkspaceID, r.Owner); err != nil {
		return fail(err)
	}
	if _, err := ParseChannelName(r.Name.s); err != nil {
		return fail(err)
	}
	audience, err := r.Audience.normalize()
	if err != nil {
		return fail(err)
	}
	if !audience.Equal(r.Audience) {
		return fail(errors.New("the organizations of the audience are not in ID order"))
	}
	if err := checkChannelSettings(r, storedZones{}); err != nil {
		return fail(err)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return Channel{r: r}, nil
}

// storedZones accepts every zone name: a stored zone is checked by its
// shape only ([RestoreChannel]).
type storedZones struct{}

func (storedZones) Load(string) (*time.Location, error) { return time.UTC, nil }

// ChannelPatch changes the settings of a channel that a person edits; a
// zero member keeps its value. Clearing the quiet hours removes them, and
// clearing the time zone removes it, which a channel with quiet hours
// refuses.
type ChannelPatch struct {
	Name       Patch[string]
	Direction  Patch[ChannelDirection]
	Content    Patch[ContentLevel]
	Digest     Patch[DigestCadence]
	MinUrgency Patch[Urgency]
	Grace      Patch[time.Duration]
	Quiet      Patch[QuietHours]
	TimeZone   Patch[string]
	Audience   Patch[ChannelAudience]
}

// IsZero reports whether the patch changes nothing.
func (p ChannelPatch) IsZero() bool {
	return p.Name.IsZero() && p.Direction.IsZero() && p.Content.IsZero() && p.MinUrgency.IsZero() && p.Grace.IsZero() &&
		p.Digest.IsZero() &&
		p.Quiet.IsZero() && p.TimeZone.IsZero() && p.Audience.IsZero()
}

// Update returns the channel with the patch applied, and the wire names
// of the settings that changed; a patch that changes nothing returns the
// channel as it is, at its revision. Only the quiet hours and the time
// zone can be cleared.
func (c Channel) Update(p ChannelPatch, at time.Time, by PrincipalID, zones Zones) (next Channel, changed []string, err error) {
	if by.IsZero() {
		return Channel{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	r := c.r
	var errs []error
	if v, ok := p.Name.Value(); ok {
		name, nameErr := ParseChannelName(v)
		r.Name, errs = name, append(errs, nameErr)
	}
	errs = append(errs,
		setRequired(&r.Direction, p.Direction, "direction"),
		setRequired(&r.Content, p.Content, "content_level"),
		setRequired(&r.MinUrgency, p.MinUrgency, "min_urgency"),
		setRequired(&r.Digest, p.Digest, digestField),
		setRequired(&r.Grace, p.Grace, fieldChannelGrace),
	)
	setOptional(&r.Quiet, p.Quiet)
	setOptional(&r.TimeZone, p.TimeZone)
	if v, ok := p.Audience.Value(); ok {
		audience, audienceErr := v.normalize()
		r.Audience, errs = audience, append(errs, audienceErr)
	} else if p.Audience.Cleared() {
		errs = append(errs, Invalid(fieldChannelAudience, ReasonRequired, "a channel always has an audience"))
	}
	if err := JoinInvalid(append(errs, checkChannelSettings(r, zones))...); err != nil {
		return Channel{}, nil, err
	}
	return c.changedTo(r, at, by)
}

// setRequired applies a patch of a setting that cannot be cleared.
func setRequired[T any](dst *T, p Patch[T], field string) error {
	if p.Cleared() {
		return Invalid(field, ReasonRequired, "the "+field+" cannot be cleared")
	}
	if v, ok := p.Value(); ok {
		*dst = v
	}
	return nil
}

// setOptional applies a patch of a setting whose zero value means none.
func setOptional[T any](dst *T, p Patch[T]) {
	if p.Cleared() {
		var zero T
		*dst = zero
	}
	if v, ok := p.Value(); ok {
		*dst = v
	}
}

// SetPaused returns the channel paused or resumed, and whether that
// changed it.
func (c Channel) SetPaused(paused bool, at time.Time, by PrincipalID) (next Channel, changed []string, err error) {
	if by.IsZero() {
		return Channel{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	r := c.r
	r.Paused = paused
	return c.changedTo(r, at, by)
}

// Removed returns the channel as its removal leaves it in results, audit
// records and the change feed: at the next revision, so every reader of
// the feed learns that the revision it knew is gone.
func (c Channel) Removed(at time.Time, by PrincipalID) (Channel, error) {
	if by.IsZero() {
		return Channel{}, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	r := c.r
	r.Revision, r.UpdatedAt, r.UpdatedBy = c.r.Revision+1, Instant(at), by
	return Channel{r: r}, nil
}

// changedTo returns the channel with the settings of r at the next
// revision, or the channel itself when r changes nothing.
func (c Channel) changedTo(r ChannelRecord, at time.Time, by PrincipalID) (next Channel, changed []string, err error) {
	changed = c.ChangedFields(Channel{r: r})
	if len(changed) == 0 {
		return c, nil, nil
	}
	r.Revision, r.UpdatedAt, r.UpdatedBy = c.r.Revision+1, Instant(at), by
	return Channel{r: r}, changed, nil
}

// ChangedFields returns the wire names of the settings in which next
// differs from c, in a fixed order.
func (c Channel) ChangedFields(next Channel) []string {
	a, b := c.r, next.r
	var out []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{fieldChannelName, a.Name != b.Name},
		{"direction", a.Direction != b.Direction},
		{"paused", a.Paused != b.Paused},
		{"content_level", a.Content != b.Content},
		{"min_urgency", a.MinUrgency != b.MinUrgency},
		{digestField, a.Digest != b.Digest},
		{fieldChannelGrace, a.Grace != b.Grace},
		{fieldChannelQuiet, a.Quiet != b.Quiet},
		{fieldChannelZone, a.TimeZone != b.TimeZone},
		{fieldChannelAudience, !a.Audience.Equal(b.Audience)},
	} {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

// Record returns the channel's settings as plain fields.
func (c Channel) Record() ChannelRecord {
	r := c.r
	r.Audience.Organizations = slices.Clone(r.Audience.Organizations)
	return r
}

// ID returns the channel's ID.
func (c Channel) ID() ChannelID { return c.r.ID }

// WorkspaceID returns the workspace the channel belongs to.
func (c Channel) WorkspaceID() WorkspaceID { return c.r.WorkspaceID }

// Revision returns the revision of the channel's settings.
func (c Channel) Revision() Revision { return c.r.Revision }

// Name returns the channel's name.
func (c Channel) Name() ChannelName { return c.r.Name }
