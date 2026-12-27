package domain_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

func channelID(c *qt.C, n byte) domain.ChannelID {
	c.Helper()
	id, err := domain.ParseChannelID("0c000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func newChannel(c *qt.C) domain.NewChannel {
	c.Helper()
	f := fixed(c)
	return domain.NewChannel{
		ID: channelID(c, 1), WorkspaceID: f.workspace, Name: "work-bot", Kind: domain.ChannelTelegram, At: created, By: f.owner,
	}
}

func createChannel(c *qt.C, in domain.NewChannel) domain.Channel {
	c.Helper()
	ch, err := domain.CreateChannel(in, zones)
	c.Assert(err, qt.IsNil)
	return ch
}

// fieldReasons returns "field: reason" for each field error joined in
// err, in order.
func fieldReasons(err error) []string {
	var out []string
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
		} else if fe, ok := errors.AsType[*domain.FieldError](err); ok {
			out = append(out, fe.Field+": "+fe.Reason)
		}
	}
	walk(err)
	return out
}

func TestCreateChannelDefaults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)

	ch := createChannel(c, newChannel(c))
	at := domain.Instant(created)
	c.Assert(reflect.DeepEqual(ch.Record(), domain.ChannelRecord{
		ID: channelID(c, 1), WorkspaceID: f.workspace, Revision: 1, Name: ch.Name(), Kind: domain.ChannelTelegram,
		Direction: domain.DirectionBoth, Content: domain.ContentTitle, MinUrgency: domain.UrgencyUrgent,
		Grace: domain.DefaultChannelGrace, Audience: domain.PersonalAudience(), Owner: f.owner,
		CreatedAt: at, UpdatedAt: at, UpdatedBy: f.owner,
	}), qt.IsTrue, qt.Commentf("%+v", ch.Record()))
	c.Assert(ch.Name().String(), qt.Equals, "work-bot")
	c.Assert(ch.ID(), qt.Equals, channelID(c, 1))
	c.Assert(ch.WorkspaceID(), qt.Equals, f.workspace)
	c.Assert(ch.Revision(), qt.Equals, domain.Revision(1))

	in := newChannel(c)
	in.Grace = domain.Set(time.Duration(0))
	c.Assert(createChannel(c, in).Record().Grace, qt.Equals, time.Duration(0), qt.Commentf("a grace of none is not the default"))

	restored, err := domain.RestoreChannel(ch.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(reflect.DeepEqual(restored, ch), qt.IsTrue, qt.Commentf("%+v", restored.Record()))
}

func TestCreateChannelReportsEveryInvalidMember(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	in := newChannel(c)
	in.Name, in.Kind, in.Direction, in.Content, in.MinUrgency = "Work Bot", "pager", "sideways", "everything", "extreme"
	in.Grace = domain.Set(90 * time.Minute * 24)
	in.Quiet = domain.QuietHours{Start: 60, End: 60}
	in.Audience = domain.ChannelAudience{Kind: domain.AudienceBound}
	_, err := domain.CreateChannel(in, zones)
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue)
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{
		"name: invalid_value", "audience.organizations: invalid_value", "kind: invalid_value", "direction: invalid_value",
		"content_level: invalid_value", "min_urgency: invalid_value", "grace_seconds: invalid_value",
		"quiet_hours: invalid_value", "time_zone: required",
	})

	for _, tc := range []struct {
		name   string
		mutate func(*domain.NewChannel)
		want   string
	}{
		{"a name with an edge hyphen", func(in *domain.NewChannel) { in.Name = "-bot" }, "name: invalid_value"},
		{"an empty name", func(in *domain.NewChannel) { in.Name = "" }, "name: required"},
		{"a long name", func(in *domain.NewChannel) { in.Name = string(make([]byte, 65)) }, "name: too_long"},
		{"a negative grace", func(in *domain.NewChannel) { in.Grace = domain.Set(-time.Second) }, "grace_seconds: invalid_value"},
		{"a grace of a fraction", func(in *domain.NewChannel) { in.Grace = domain.Set(1500 * time.Millisecond) }, "grace_seconds: invalid_value"},
		{"a zone the database lacks", func(in *domain.NewChannel) { in.TimeZone = "Europe/Atlantis" }, "time_zone: invalid_value"},
		{"a zone that is no name", func(in *domain.NewChannel) { in.TimeZone = "../etc/passwd" }, "time_zone: invalid_value"},
		{"a quiet minute past the day", func(in *domain.NewChannel) {
			in.Quiet, in.TimeZone = domain.QuietHours{Start: 0, End: 1440}, "UTC"
		}, "quiet_hours: invalid_value"},
	} {
		broken := newChannel(c)
		tc.mutate(&broken)
		_, createErr := domain.CreateChannel(broken, zones)
		c.Assert(fieldReasons(createErr), qt.DeepEquals, []string{tc.want}, qt.Commentf("%s", tc.name))
	}

	in = newChannel(c)
	in.ID = domain.ChannelID{}
	_, err = domain.CreateChannel(in, zones)
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{"id: required"})

	in = newChannel(c)
	in.TimeZone = "Europe/Prague"
	_, err = domain.CreateChannel(in, nil)
	c.Assert(err, qt.ErrorMatches, "no time zone database is configured")
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsFalse, qt.Commentf("a missing database is not invalid input"))
}

func TestChannelAudienceRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	acme, beta := orgID(c, 1), orgID(c, 2)

	many := make([]domain.OrganizationID, domain.MaxChannelOrganizations+1)
	for i := range many {
		many[i] = orgID(c, byte(i+1))
	}
	for _, tc := range []struct {
		name string
		in   domain.ChannelAudience
		want string
	}{
		{"personal", domain.PersonalAudience(), ""},
		{
			"personal with an organization",
			domain.ChannelAudience{Kind: domain.AudiencePersonal, Organizations: []domain.OrganizationID{acme}},
			"audience.organizations: invalid_value",
		},
		{
			"personal with the flag",
			domain.ChannelAudience{Kind: domain.AudiencePersonal, Personal: true},
			"audience.organizations: invalid_value",
		},
		{"organizations", domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{beta, acme}}, ""},
		{"organizations and personal", domain.ChannelAudience{
			Kind: domain.AudienceOrganizations, Personal: true, Organizations: []domain.OrganizationID{acme},
		}, ""},
		{"organizations without one", domain.ChannelAudience{Kind: domain.AudienceOrganizations}, "audience.organizations: invalid_value"},
		{"the most organizations", domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: many[1:]}, ""},
		{
			"too many organizations",
			domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: many},
			"audience.organizations: invalid_value",
		},
		{
			"an organization twice",
			domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{acme, acme}},
			"audience.organizations: duplicate",
		},
		{
			"a missing organization ID",
			domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{{}}},
			"audience.organizations: invalid_id",
		},
		{"bound", domain.BoundAudience(acme), ""},
		{
			"bound to two",
			domain.ChannelAudience{Kind: domain.AudienceBound, Organizations: []domain.OrganizationID{acme, beta}},
			"audience.organizations: invalid_value",
		},
		{
			"bound and personal",
			domain.ChannelAudience{Kind: domain.AudienceBound, Personal: true, Organizations: []domain.OrganizationID{acme}},
			"audience.organizations: invalid_value",
		},
		{"an unknown kind", domain.ChannelAudience{Kind: "everyone"}, "audience: invalid_value"},
	} {
		in := newChannel(c)
		in.Audience = tc.in
		ch, err := domain.CreateChannel(in, zones)
		if tc.want != "" {
			c.Assert(fieldReasons(err), qt.DeepEquals, []string{tc.want}, qt.Commentf("%s", tc.name))
			continue
		}
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
		got := ch.Record().Audience.Organizations
		c.Assert(slices.IsSortedFunc(got, func(a, b domain.OrganizationID) int {
			return slices.Compare([]byte(a.String()), []byte(b.String()))
		}), qt.IsTrue, qt.Commentf("%s: the organizations are in ID order", tc.name))
		c.Assert(got, qt.HasLen, len(tc.in.Organizations))
	}

	c.Assert(domain.PersonalAudience().Captured(), qt.Equals, domain.Inherited())
	c.Assert(domain.BoundAudience(acme).Captured(), qt.Equals,
		domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme})
	named := domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{acme}}
	c.Assert(named.Captured(), qt.Equals, domain.Inherited(), qt.Commentf("only a bound channel assigns an organization"))
}

func TestChannelAudienceCarries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	acme, beta := orgID(c, 1), orgID(c, 2)

	personal := domain.TaskOrigins(domain.OrganizationID{}, domain.TaskContent{Typed: true})
	ofAcme := domain.TaskOrigins(acme, domain.TaskContent{Typed: true})
	acmeWithBeta := domain.TaskOrigins(acme, domain.TaskContent{Typed: true, Evidence: []domain.Origin{domain.OrganizationOrigin(beta)}})
	acmeWithPersonal := domain.TaskOrigins(acme, domain.TaskContent{Typed: true, Evidence: []domain.Origin{domain.PersonalOrigin()}})
	movedToBeta := domain.TaskOrigins(beta, domain.TaskContent{Evidence: []domain.Origin{domain.OrganizationOrigin(acme)}})
	unknown := domain.TaskOrigins(acme, domain.TaskContent{Typed: true, Unknown: true})
	empty := domain.NoteOrigins{Effective: acme}

	orgs := func(personal bool, ids ...domain.OrganizationID) domain.ChannelAudience {
		return domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: personal, Organizations: ids}
	}
	for _, tc := range []struct {
		name     string
		audience domain.ChannelAudience
		origins  domain.NoteOrigins
		want     bool
	}{
		{"personal carries personal", domain.PersonalAudience(), personal, true},
		{"personal refuses an organization", domain.PersonalAudience(), ofAcme, false},
		{"named carries its organization", orgs(false, acme), ofAcme, true},
		{"named refuses another organization", orgs(false, beta), ofAcme, false},
		{"named refuses personal without the flag", orgs(false, acme), personal, false},
		{"named carries personal with the flag", orgs(true, acme), personal, true},
		{"mixed needs every organization", orgs(false, acme), acmeWithBeta, false},
		{"mixed with every organization", orgs(false, acme, beta), acmeWithBeta, true},
		{"mixed with personal evidence needs the flag", orgs(false, acme), acmeWithPersonal, false},
		{"mixed with personal evidence and the flag", orgs(true, acme), acmeWithPersonal, true},
		{"the effective organization counts without typed content", orgs(false, acme), movedToBeta, false},
		{"both the effective organization and the evidence", orgs(false, acme, beta), movedToBeta, true},
		{"unknown content never leaves", orgs(true, acme, beta), unknown, false},
		{"no attributed content never leaves", orgs(true, acme), empty, false},
		{"bound carries its organization", domain.BoundAudience(acme), ofAcme, true},
		{"bound refuses personal", domain.BoundAudience(acme), personal, false},
		{"bound refuses another organization", domain.BoundAudience(acme), acmeWithBeta, false},
	} {
		c.Assert(tc.audience.Carries(tc.origins), qt.Equals, tc.want, qt.Commentf("%s", tc.name))
	}
}

// TestChannelAudienceCarriesProperty checks Carries against an oracle
// written apart from it, over random audiences and origins: a task is
// carried exactly when its origin set is not empty and the audience
// allows its effective organization and each origin, where personal is
// allowed by a personal audience or a flagged one of organizations, an
// organization only by an audience that names it, and unknown by none.
func TestChannelAudienceCarriesProperty(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	orgs := []domain.OrganizationID{orgID(c, 1), orgID(c, 2), orgID(c, 3)}

	rapid.Check(t, func(t *rapid.T) {
		audience := drawAudience(t, orgs)
		allowed := func(o domain.Origin) bool {
			switch o.Scope {
			case domain.OriginPersonal:
				return audience.Kind == domain.AudiencePersonal || audience.Personal
			case domain.OriginOrganization:
				return slices.Contains(audience.Organizations, o.Organization)
			case domain.OriginUnknown:
			}
			return false
		}

		var effective domain.OrganizationID
		if rapid.Bool().Draw(t, "has an organization") {
			effective = rapid.SampledFrom(orgs).Draw(t, "effective")
		}
		origins := make([]domain.Origin, rapid.IntRange(0, 4).Draw(t, "origins"))
		want := len(origins) > 0 && allowed(domain.TypedOrigin(effective))
		for i := range origins {
			origins[i] = drawOrigin(t, orgs, i)
			want = want && allowed(origins[i])
			if got := audience.Allows(origins[i]); got != allowed(origins[i]) {
				t.Fatalf("Allows(%+v) = %v for %+v", origins[i], got, audience)
			}
		}
		n := domain.NoteOrigins{Effective: effective, Origins: domain.NewOriginSet(origins...)}
		if got := audience.Carries(n); got != want {
			t.Fatalf("Carries = %v, want %v, for audience %+v and origins %+v", got, want, audience, n)
		}
	})
}

// drawAudience draws a personal audience, one of some of orgs with or
// without personal tasks, or one bound to one of them.
func drawAudience(t *rapid.T, orgs []domain.OrganizationID) domain.ChannelAudience {
	switch rapid.IntRange(0, 2).Draw(t, "kind") {
	case 0:
		return domain.PersonalAudience()
	case 1:
		a := domain.ChannelAudience{Kind: domain.AudienceOrganizations, Personal: rapid.Bool().Draw(t, "personal")}
		for i, id := range orgs {
			if i == 0 || rapid.Bool().Draw(t, fmt.Sprintf("names %d", i)) {
				a.Organizations = append(a.Organizations, id)
			}
		}
		return a
	default:
		return domain.BoundAudience(rapid.SampledFrom(orgs).Draw(t, "bound"))
	}
}

// drawOrigin draws a personal origin, one of one of orgs, or an unknown
// one.
func drawOrigin(t *rapid.T, orgs []domain.OrganizationID, i int) domain.Origin {
	switch rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("origin %d", i)) {
	case 0:
		return domain.PersonalOrigin()
	case 1:
		return domain.OrganizationOrigin(rapid.SampledFrom(orgs).Draw(t, fmt.Sprintf("organization %d", i)))
	default:
		return domain.UnknownOrigin()
	}
}

func minute(c *qt.C, s string) domain.DayMinute {
	c.Helper()
	m, err := domain.ParseDayMinute(s)
	c.Assert(err, qt.IsNil)
	return m
}

func TestDayMinute(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, s := range []string{"00:00", "07:05", "22:30", "23:59"} {
		c.Assert(minute(c, s).String(), qt.Equals, s)
	}
	c.Assert(minute(c, "22:30"), qt.Equals, domain.DayMinute(1350))
	for _, s := range []string{"", "7:05", "24:00", "12:60", "12-30", "ab:cd", "12:345", " 2:30"} {
		_, err := domain.ParseDayMinute(s)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%q", s))
	}
	c.Assert(domain.DayMinute(-1).Valid(), qt.IsFalse)
	c.Assert(domain.DayMinute(1439).Valid(), qt.IsTrue)
	c.Assert(domain.DayMinute(1440).Valid(), qt.IsFalse)
}

func zone(c *qt.C, name string) *time.Location {
	c.Helper()
	loc, err := zones.Load(name)
	c.Assert(err, qt.IsNil)
	return loc
}

func TestQuietHoursUntil(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	prague, newYork := zone(c, "Europe/Prague"), zone(c, "America/New_York")
	night := domain.QuietHours{Start: minute(c, "22:00"), End: minute(c, "07:00")}
	lunch := domain.QuietHours{Start: minute(c, "12:00"), End: minute(c, "13:00")}
	small := domain.QuietHours{Start: minute(c, "01:30"), End: minute(c, "02:30")}
	early := domain.QuietHours{Start: minute(c, "00:30"), End: minute(c, "02:30")}
	almostAllDay := domain.QuietHours{Start: minute(c, "02:01"), End: minute(c, "02:00")}

	for _, tc := range []struct {
		name  string
		q     domain.QuietHours
		at    time.Time
		until time.Time
	}{
		{"before the window", lunch, time.Date(2026, 11, 30, 11, 59, 59, 0, prague), time.Time{}},
		{"the first instant", lunch, time.Date(2026, 11, 30, 12, 0, 0, 0, prague), time.Date(2026, 11, 30, 13, 0, 0, 0, prague)},
		{"the last instant", lunch, time.Date(2026, 11, 30, 12, 59, 59, 999, prague), time.Date(2026, 11, 30, 13, 0, 0, 0, prague)},
		{"the end is outside", lunch, time.Date(2026, 11, 30, 13, 0, 0, 0, prague), time.Time{}},
		{"over midnight, before it", night, time.Date(2026, 11, 30, 23, 15, 0, 0, prague), time.Date(2026, 12, 1, 7, 0, 0, 0, prague)},
		{"over midnight, after it", night, time.Date(2026, 12, 1, 6, 59, 0, 0, prague), time.Date(2026, 12, 1, 7, 0, 0, 0, prague)},
		{"over midnight, by day", night, time.Date(2026, 12, 1, 12, 0, 0, 0, prague), time.Time{}},
		// Prague skips 02:00 to 03:00 on 2026-03-29: the night is an
		// hour shorter, and a window that ends in the gap ends with it.
		{"a night with a skipped hour", night, time.Date(2026, 3, 28, 23, 0, 0, 0, prague), time.Date(2026, 3, 29, 7, 0, 0, 0, prague)},
		{"an end the clocks skip", small, time.Date(2026, 3, 29, 1, 45, 0, 0, prague), time.Date(2026, 3, 29, 3, 0, 0, 0, prague)},
		// New York skips the only non-quiet minute on March 8.
		{
			"the clock skips the break", almostAllDay, time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 9, 2, 0, 0, 0, newYork),
		},
		// New York repeats 01:00 to 02:00 on 2026-11-01, at 06:00 UTC.
		// The wall clock decides: a window that holds the whole hour is
		// an hour longer, and one that begins at 01:30 ends when the
		// clock goes back to 01:00 and begins again half an hour later.
		{"a repeated hour in the window", early, time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC), time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)},
		{"a window the clock steps out of", small, time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC), time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)},
		{"the hour between the two passes", small, time.Date(2026, 11, 1, 6, 15, 0, 0, time.UTC), time.Time{}},
		{"the second pass", small, time.Date(2026, 11, 1, 6, 45, 0, 0, time.UTC), time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)},
	} {
		loc := prague
		if tc.at.Location() == time.UTC {
			loc = newYork
		}
		until, quiet := tc.q.Until(tc.at, loc)
		c.Assert(quiet, qt.Equals, !tc.until.IsZero(), qt.Commentf("%s", tc.name))
		c.Assert(until.Equal(tc.until), qt.IsTrue, qt.Commentf("%s: until %s, want %s", tc.name, until, tc.until))
		c.Assert(tc.q.Quiet(tc.at, loc), qt.Equals, quiet, qt.Commentf("%s", tc.name))
	}

	_, quiet := (domain.QuietHours{}).Until(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), time.UTC)
	c.Assert(quiet, qt.IsFalse, qt.Commentf("no quiet hours are never quiet, also at midnight"))
}

// TestQuietHoursUntilProperty checks, over the pinned zones and instants
// around their clock changes, that the end of a stretch of quiet hours
// is after the instant asked about, is itself outside the window, and
// that every minute in between is quiet: the stretch has no hole and
// does not end early.
func TestQuietHoursUntilProperty(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	names := []string{"Europe/Prague", "UTC", "America/New_York", "Asia/Kolkata", "Australia/Lord_Howe", "Pacific/Chatham", "America/St_Johns"}
	locs := make([]*time.Location, len(names))
	for i, name := range names {
		locs[i] = zone(c, name)
	}
	// Days of 2026 on which one of the zones changes its clock, and one
	// on which none does.
	days := []time.Time{
		time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
	}

	rapid.Check(t, func(t *rapid.T) {
		loc := rapid.SampledFrom(locs).Draw(t, "zone")
		q := domain.QuietHours{
			Start: domain.DayMinute(rapid.IntRange(0, 1439).Draw(t, "start")),
			End:   domain.DayMinute(rapid.IntRange(0, 1439).Draw(t, "end")),
		}
		if q.Start == q.End {
			t.Skip("a window without a length is refused")
		}
		at := rapid.SampledFrom(days).Draw(t, "day").
			Add(time.Duration(rapid.IntRange(-36*3600, 36*3600).Draw(t, "seconds")) * time.Second)
		until, quiet := q.Until(at, loc)
		if !quiet {
			if q.Quiet(at, loc) {
				t.Fatalf("%s is quiet in %s for %+v, but Until says it is not", at, loc, q)
			}
			return
		}
		if !until.After(at) {
			t.Fatalf("the window %+v in %s ends at %s, not after %s", q, loc, until, at)
		}
		if q.Quiet(until, loc) {
			t.Fatalf("the window %+v in %s is still quiet at its end %s (asked at %s)", q, loc, until, at)
		}
		// Check the first non-quiet minute independently. In these zones
		// the spring jump can skip the entire break once, never twice.
		want := at.Truncate(time.Minute)
		limit := want.Add(48 * time.Hour)
		for want.Before(limit) && q.Quiet(want, loc) {
			want = want.Add(time.Minute)
		}
		if !want.Before(limit) || !until.Equal(want) {
			t.Fatalf("the window %+v in %s ends at %s, want %s (asked at %s)", q, loc, until, want, at)
		}
	})
}

func TestChannelUpdate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	ch := createChannel(c, newChannel(c))
	later := created.Add(time.Hour)

	same, changed, err := ch.Update(domain.ChannelPatch{Direction: domain.Set(domain.DirectionBoth)}, later, f.other, zones)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.HasLen, 0)
	c.Assert(reflect.DeepEqual(same, ch), qt.IsTrue, qt.Commentf("a patch that changes nothing keeps the revision and the stamps"))
	c.Assert((domain.ChannelPatch{}).IsZero(), qt.IsTrue)

	night := domain.QuietHours{Start: minute(c, "22:00"), End: minute(c, "07:00")}
	acme := orgID(c, 1)
	p := domain.ChannelPatch{
		Name: domain.Set("home-bot"), Direction: domain.Set(domain.DirectionOutbound), Content: domain.Set(domain.ContentGeneric),
		MinUrgency: domain.Set(domain.UrgencyNormal), Grace: domain.Set(time.Duration(0)), Quiet: domain.Set(night),
		TimeZone: domain.Set("Europe/Prague"), Audience: domain.Set(domain.BoundAudience(acme)),
	}
	c.Assert(p.IsZero(), qt.IsFalse)
	next, changed, err := ch.Update(p, later, f.other, zones)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{
		"name", "direction", "content_level", "min_urgency", "grace_seconds", "quiet_hours", "time_zone", "audience",
	})
	r := next.Record()
	c.Assert(r.Revision, qt.Equals, domain.Revision(2))
	c.Assert(r.UpdatedAt, qt.Equals, domain.Instant(later))
	c.Assert(r.UpdatedBy, qt.Equals, f.other)
	c.Assert(r.Owner, qt.Equals, f.owner, qt.Commentf("an edit by another principal keeps the owner"))
	c.Assert(r.Name.String(), qt.Equals, "home-bot")
	c.Assert([]any{r.Direction, r.Content, r.MinUrgency, r.Grace, r.Quiet, r.TimeZone}, qt.DeepEquals,
		[]any{domain.DirectionOutbound, domain.ContentGeneric, domain.UrgencyNormal, time.Duration(0), night, "Europe/Prague"})
	c.Assert(r.Audience.Equal(domain.BoundAudience(acme)), qt.IsTrue)

	_, _, err = next.Update(domain.ChannelPatch{TimeZone: domain.Clear[string]()}, later, f.owner, zones)
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{"time_zone: required"}, qt.Commentf("quiet hours keep their zone"))
	cleared, changed, err := next.Update(domain.ChannelPatch{
		TimeZone: domain.Clear[string](), Quiet: domain.Clear[domain.QuietHours](),
	}, later, f.owner, zones)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"quiet_hours", "time_zone"})
	c.Assert(cleared.Record().Quiet.IsZero(), qt.IsTrue)

	_, _, err = ch.Update(domain.ChannelPatch{
		Direction: domain.Clear[domain.ChannelDirection](), Content: domain.Clear[domain.ContentLevel](),
		MinUrgency: domain.Clear[domain.Urgency](), Grace: domain.Clear[time.Duration](),
		Audience: domain.Clear[domain.ChannelAudience](), Name: domain.Set("Not A Slug"),
	}, later, f.owner, zones)
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{
		"name: invalid_value", "direction: required", "content_level: required", "min_urgency: required",
		"grace_seconds: required", "audience: required",
	})
	_, _, err = ch.Update(p, later, domain.PrincipalID{}, zones)
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{"actor: required"})

	paused, changed, err := ch.SetPaused(true, later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"paused"})
	c.Assert(paused.Record().Paused, qt.IsTrue)
	c.Assert(paused.Revision(), qt.Equals, domain.Revision(2))
	again, changed, err := paused.SetPaused(true, later.Add(time.Minute), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.HasLen, 0)
	c.Assert(reflect.DeepEqual(again, paused), qt.IsTrue)
	_, _, err = ch.SetPaused(true, later, domain.PrincipalID{})
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{"actor: required"})

	removed, err := paused.Removed(later.Add(time.Hour), f.other)
	c.Assert(err, qt.IsNil)
	r = removed.Record()
	c.Assert([]any{r.Revision, r.UpdatedAt, r.Paused}, qt.DeepEquals, []any{domain.Revision(3), domain.Instant(later.Add(time.Hour)), true},
		qt.Commentf("a removal is the revision after the last, with nothing else changed"))
	c.Assert(r.UpdatedBy, qt.Equals, f.other)
	_, err = paused.Removed(later, domain.PrincipalID{})
	c.Assert(fieldReasons(err), qt.DeepEquals, []string{"actor: required"})
}

func TestRestoreChannelRefusesCorruptRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	good := createChannel(c, newChannel(c)).Record()

	for _, tc := range []struct {
		name   string
		mutate func(*domain.ChannelRecord)
	}{
		{"revision 0", func(r *domain.ChannelRecord) { r.Revision = 0 }},
		{"no owner", func(r *domain.ChannelRecord) { r.Owner = domain.PrincipalID{} }},
		{"no update time", func(r *domain.ChannelRecord) { r.UpdatedAt = time.Time{} }},
		{"no name", func(r *domain.ChannelRecord) { r.Name = domain.ChannelName{} }},
		{"an unknown kind", func(r *domain.ChannelRecord) { r.Kind = "pager" }},
		{"an unknown direction", func(r *domain.ChannelRecord) { r.Direction = "" }},
		{"an unknown content level", func(r *domain.ChannelRecord) { r.Content = "all" }},
		{"an unknown urgency", func(r *domain.ChannelRecord) { r.MinUrgency = "" }},
		{"a grace out of range", func(r *domain.ChannelRecord) { r.Grace = 25 * time.Hour }},
		{"quiet hours without a zone", func(r *domain.ChannelRecord) { r.Quiet = domain.QuietHours{Start: 1, End: 2} }},
		{"an audience without a kind", func(r *domain.ChannelRecord) { r.Audience = domain.ChannelAudience{} }},
		{"organizations out of order", func(r *domain.ChannelRecord) {
			r.Audience = domain.ChannelAudience{Kind: domain.AudienceOrganizations, Organizations: []domain.OrganizationID{orgID(c, 2), orgID(c, 1)}}
		}},
	} {
		r := good
		tc.mutate(&r)
		_, err := domain.RestoreChannel(r)
		c.Assert(errors.Is(err, domain.ErrCorruptRecord), qt.IsTrue, qt.Commentf("%s: %v", tc.name, err))
		c.Assert(errors.Is(err, domain.ErrValidation), qt.IsFalse, qt.Commentf("%s is not invalid input", tc.name))
	}

	r := good
	r.TimeZone = "Mars/Olympus_Mons"
	_, err := domain.RestoreChannel(r)
	c.Assert(err, qt.IsNil, qt.Commentf("a stored zone the database dropped does not make the channel unreadable"))
}

func TestUrgencyAtLeast(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	all := domain.Urgencies()
	for i, u := range all {
		for j, threshold := range all {
			c.Assert(u.AtLeast(threshold), qt.Equals, i >= j, qt.Commentf("%s at least %s", u, threshold))
		}
		c.Assert(domain.Urgency("extreme").AtLeast(u), qt.IsFalse)
		c.Assert(u.AtLeast("extreme"), qt.IsFalse)
	}
	c.Assert(domain.Urgency("").AtLeast(""), qt.IsFalse)
}
