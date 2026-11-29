package domain_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

// The tests of this file state the owner's hard routing rules
// (docs/security-and-policy.md §1) on hand-built notes, one test per rule,
// and the origin machine checks each of them as a named property over
// sequences of captures, moves, assignments and group changes.

// orgs names three organizations: Acme, Beta and Corp.
type orgs struct{ acme, beta, corp domain.OrganizationID }

func threeOrgs(c *qt.C) orgs {
	c.Helper()
	return orgs{acme: orgID(c, 1), beta: orgID(c, 2), corp: orgID(c, 3)}
}

func (o orgs) all() []domain.OrganizationID { return []domain.OrganizationID{o.acme, o.beta, o.corp} }

// allowAll and allowNone are personal_sources_allowed settings of every
// organization.
func allowAll(domain.OrganizationID) bool  { return true }
func allowNone(domain.OrganizationID) bool { return false }

func TestGeneralKeyIsEligibleForEveryNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	notes := map[string]domain.NoteOrigins{
		"personal":     typedNote(domain.OrganizationID{}),
		"acme":         typedNote(o.acme),
		"mixed":        typedNote(o.acme, domain.OrganizationOrigin(o.beta)),
		"unknown":      capturedNote(o.acme, domain.UnknownOrigin()),
		"with nothing": {},
	}
	for name, n := range notes {
		c.Assert(n.GeneralKeyEligible(), qt.IsTrue, qt.Commentf("%s", name))
	}
}

func TestOrganizationKeyNeedsTheEffectiveOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	acmeNote := typedNote(o.acme)
	c.Assert(acmeNote.OrganizationKeyEligible(o.acme), qt.IsTrue)
	c.Assert(acmeNote.OrganizationKeyEligible(o.beta), qt.IsFalse)
	// Every origin is Acme's, but the note is Beta's now: hand-built so
	// that only the effective organization refuses it.
	stale := domain.NoteOrigins{Effective: o.beta, Origins: domain.NewOriginSet(domain.OrganizationOrigin(o.acme))}
	c.Assert(stale.OrganizationKeyEligible(o.acme), qt.IsFalse, qt.Commentf("the note is not Acme's"))
	empty := domain.NoteOrigins{Effective: o.acme}
	c.Assert(empty.OrganizationKeyEligible(o.acme), qt.IsFalse, qt.Commentf("a note without origins"))
}

func TestPersonalNoteIsNeverEligibleForAnOrganizationKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	typed := typedNote(domain.OrganizationID{})
	// Captured from Acme's Slack, nothing typed, then moved to Inbox: its
	// only origin is Acme's, but the note is personal.
	capturedThenInbox := capturedNote(domain.OrganizationID{}, domain.OrganizationOrigin(o.acme))
	c.Assert(slices.Equal(capturedThenInbox.Origins.Origins(), []domain.Origin{domain.OrganizationOrigin(o.acme)}), qt.IsTrue)
	for _, n := range []domain.NoteOrigins{typed, capturedThenInbox} {
		for _, org := range append(o.all(), domain.OrganizationID{}) {
			c.Assert(n.OrganizationKeyEligible(org), qt.IsFalse, qt.Commentf("%+v for %s", n, org))
		}
	}
	c.Assert(typed.Origins.PersonalChannelEligible(allowNone), qt.IsTrue, qt.Commentf("personal content always reaches a personal channel"))
}

func TestOtherOrganizationsOriginRefusesTheKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	acme := []domain.Origin{domain.OrganizationOrigin(o.acme)}
	tests := map[string]domain.NoteOrigins{
		// Captured from Acme, then the user typed into it in Beta's group.
		"moved to Beta with typed content": typedNote(o.beta, acme...),
		// Captured from Acme, nothing typed, then assigned to Beta.
		"assigned to Beta": capturedNote(o.beta, acme...),
	}
	for name, n := range tests {
		c.Assert(n.OrganizationKeyEligible(o.beta), qt.IsFalse, qt.Commentf("%s: Beta's key and the Acme origin", name))
		c.Assert(n.OrganizationKeyEligible(o.acme), qt.IsFalse, qt.Commentf("%s: Acme's key and a note of Beta", name))
		c.Assert(n.GeneralKeyEligible(), qt.IsTrue)
	}
	unknown := typedNote(o.acme, domain.UnknownOrigin())
	c.Assert(unknown.OrganizationKeyEligible(o.acme), qt.IsFalse, qt.Commentf("unknown content is no organization's"))
	personal := typedNote(o.acme, domain.PersonalOrigin())
	c.Assert(personal.OrganizationKeyEligible(o.acme), qt.IsFalse, qt.Commentf("personal evidence in an Acme note"))
	c.Assert([]bool{personal.Origins.Mixed(), typedNote(o.acme, acme...).Origins.Mixed()}, qt.DeepEquals,
		[]bool{true, false})
}

// acmeCapture is a task in Acme's group that holds only evidence captured
// from Acme's Slack: a source edge, no typed content.
type acmeCapture struct {
	p        placeSet
	task     domain.Task
	evidence []domain.Origin
}

func newAcmeCapture(c *qt.C) acmeCapture {
	c.Helper()
	p := places(c)
	return acmeCapture{
		p: p, task: taskIn(c, p.root, domain.Group{}, domain.Inherited()),
		evidence: []domain.Origin{domain.OrganizationOrigin(p.org)},
	}
}

// route returns the note as key routing sees the task in group.
func (a acmeCapture) route(c *qt.C, task domain.Task, group, parent domain.Group) domain.NoteOrigins {
	c.Helper()
	effective, err := task.EffectiveOrganization(group, parent)
	c.Assert(err, qt.IsNil)
	return capturedNote(effective, a.evidence...)
}

func TestAcmeCaptureMovedToInboxIsPersonal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	a := newAcmeCapture(c)
	c.Assert(a.route(c, a.task, a.p.root, domain.Group{}).OrganizationKeyEligible(a.p.org), qt.IsTrue,
		qt.Commentf("in Acme's group, the capture is Acme's"))
	inbox, _, err := a.task.Move(domain.Group{}, domain.Group{}, "V", created.Add(time.Minute), fixed(c).owner)
	c.Assert(err, qt.IsNil)
	n := a.route(c, inbox, domain.Group{}, domain.Group{})
	// The move added no origin: the only one is still Acme's, and the
	// effective organization alone refuses Acme's key.
	c.Assert(slices.Equal(n.Origins.Origins(), a.evidence), qt.IsTrue)
	c.Assert(n.Effective.IsZero(), qt.IsTrue)
	c.Assert(n.OrganizationKeyEligible(a.p.org), qt.IsFalse)
	c.Assert(n.OrganizationKeyEligible(orgID(c, 2)), qt.IsFalse)
	c.Assert(n.GeneralKeyEligible(), qt.IsTrue)
}

func TestAcmeCaptureAssignedToBetaIsGeneralOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	a := newAcmeCapture(c)
	beta := orgID(c, 2)
	assigned, fields, err := a.task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: beta},
		created.Add(time.Minute), fixed(c).owner)
	c.Assert(err, qt.IsNil)
	c.Assert(fields, qt.DeepEquals, []string{"organization_assignment", "organization_id"})
	n := a.route(c, assigned, a.p.root, domain.Group{})
	c.Assert(n.Effective == beta, qt.IsTrue)
	c.Assert(n.OrganizationKeyEligible(beta), qt.IsFalse, qt.Commentf("Beta's key and the Acme origin"))
	c.Assert(n.OrganizationKeyEligible(a.p.org), qt.IsFalse, qt.Commentf("Acme's key and a note of Beta"))
	c.Assert(n.GeneralKeyEligible(), qt.IsTrue)
}

func TestPersonalSourcesAllowedDecidesChannelsOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	onlyAcme := func(id domain.OrganizationID) bool { return id == o.acme }
	tests := []struct {
		name    string
		note    domain.NoteOrigins
		channel bool
	}{
		{"an Acme note", typedNote(o.acme), true},
		{"a Beta note", typedNote(o.beta), false},
		{"Acme with personal evidence", typedNote(o.acme, domain.PersonalOrigin()), true},
		{"Acme with Beta evidence", typedNote(o.acme, domain.OrganizationOrigin(o.beta)), false},
		{"a personal note", typedNote(domain.OrganizationID{}), true},
		{"unknown evidence", capturedNote(domain.OrganizationID{}, domain.UnknownOrigin()), false},
		{"unattributed content", domain.TaskOrigins(o.acme, domain.TaskContent{Typed: true, Unknown: true}), false},
		{"a scope this build does not know", capturedNote(domain.OrganizationID{}, domain.Origin{Scope: "shared"}), false},
		{"nothing", domain.NoteOrigins{}, false},
	}
	for _, tc := range tests {
		c.Assert(tc.note.Origins.PersonalChannelEligible(onlyAcme), qt.Equals, tc.channel, qt.Commentf("%s", tc.name))
		c.Assert(tc.note.Origins.PersonalChannelEligible(allowNone), qt.Equals,
			tc.channel && !slices.ContainsFunc(tc.note.Origins.Origins(), isOrganization), qt.Commentf("%s, all off", tc.name))
	}
	// The setting takes part in no key decision: the predicate does not
	// take it, and a note with Acme's and personal content stays
	// general-only with Acme's setting on.
	mixed := typedNote(o.acme, domain.PersonalOrigin())
	c.Assert(mixed.Origins.PersonalChannelEligible(allowAll), qt.IsTrue)
	c.Assert(mixed.OrganizationKeyEligible(o.acme), qt.IsFalse)
}

func isOrganization(o domain.Origin) bool { return o.Scope == domain.OriginOrganization }

func TestAssignmentAndMoveRouteAtOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	beta := orgID(c, 2)
	owner := fixed(c).owner
	key := domain.SortKey("V")
	task := taskIn(c, p.root, domain.Group{}, domain.Inherited())
	route := func(task domain.Task, group, parent domain.Group) domain.NoteOrigins {
		c.Helper()
		effective, err := task.EffectiveOrganization(group, parent)
		c.Assert(err, qt.IsNil)
		return typedNote(effective)
	}
	c.Assert(route(task, p.root, domain.Group{}).OrganizationKeyEligible(p.org), qt.IsTrue)
	// An MCP client's assignment needs nothing more: the next request
	// routes by it.
	assigned, _, err := task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: beta},
		created.Add(time.Minute), owner)
	c.Assert(err, qt.IsNil)
	n := route(assigned, p.root, domain.Group{})
	c.Assert([]bool{n.OrganizationKeyEligible(beta), n.OrganizationKeyEligible(p.org)}, qt.DeepEquals, []bool{true, false})
	// A move of the inherited task to Inbox makes it personal at once.
	inbox, _, err := task.Move(domain.Group{}, domain.Group{}, key, created.Add(time.Minute), owner)
	c.Assert(err, qt.IsNil)
	n = route(inbox, domain.Group{}, domain.Group{})
	c.Assert(n.Effective.IsZero(), qt.IsTrue)
	c.Assert(n.OrganizationKeyEligible(p.org), qt.IsFalse)
}

func TestOriginCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	acme := orgID(c, 1)
	valid := []domain.Origin{domain.PersonalOrigin(), domain.UnknownOrigin(), domain.OrganizationOrigin(acme)}
	for _, o := range valid {
		c.Assert(o.Check(), qt.IsNil, qt.Commentf("%+v", o))
	}
	invalid := []domain.Origin{
		{Scope: domain.OriginOrganization},
		{Scope: domain.OriginPersonal, Organization: acme},
		{Scope: domain.OriginUnknown, Organization: acme},
		{Scope: "shared"},
		{},
	}
	for _, o := range invalid {
		c.Assert(o.Check(), qt.Not(qt.IsNil), qt.Commentf("%+v", o))
	}
	c.Assert(domain.TypedOrigin(domain.OrganizationID{}), qt.Equals, domain.PersonalOrigin())
	c.Assert(domain.TypedOrigin(acme), qt.Equals, domain.OrganizationOrigin(acme))
	set := domain.NewOriginSet(domain.OrganizationOrigin(acme), domain.PersonalOrigin(), domain.OrganizationOrigin(acme))
	c.Assert(slices.Equal(set.Origins(), []domain.Origin{domain.OrganizationOrigin(acme), domain.PersonalOrigin()}), qt.IsTrue,
		qt.Commentf("%+v", set.Origins()))
	c.Assert(set.Mixed(), qt.IsTrue)
}

// originModel is the origin machine's world: groups whose organizations
// change, one task, its provenance and the evidence collected for it, and
// each organization's personal_sources_allowed.
type originModel struct {
	orgs []domain.OrganizationID
	// roots are the root groups by their organization: index 0 has none,
	// index i has orgs[i-1]. Every entry has the same group ID, so a
	// change of the group's organization is a pick of another entry.
	roots []domain.Group
	// subs are the subgroup under the current root, by its own
	// organization in the same way.
	subs     []domain.Group
	root     int
	sub      int
	task     domain.Task
	place    string // "inbox", "root" or "sub"
	evidence []domain.Origin
	allows   map[domain.OrganizationID]bool
	at       time.Time
	// edges and overrides are the task's provenance, built from kit and
	// read by the domain.
	kit       contentEdges
	edges     []domain.ProvenanceEdge
	overrides []domain.FieldOverride
	// The model's own account of the provenance, kept without the
	// domain's code: whether an edge records the creation, whether it or
	// an edit of the title, excerpt or details is typed, and whether an
	// edge summarizes or derives from nothing it names.
	hasCreation, typed, unattributed bool
	// overrideOf is the override of each field the task can have.
	overrideOf map[string]domain.FieldOverride
}

func newOriginModel(c *qt.C) *originModel {
	o := threeOrgs(c)
	m := &originModel{
		orgs: o.all(), allows: map[domain.OrganizationID]bool{}, at: created, kit: newContentEdges(c),
		overrideOf: map[string]domain.FieldOverride{},
	}
	for _, f := range domain.OverrideFields() {
		m.overrideOf[f] = overrideOf(c, f)
	}
	root := newGroup(c, 1, domain.Group{}, "Work", "V")
	sub := newGroup(c, 2, root, "Passports", "V")
	for _, org := range append([]domain.OrganizationID{{}}, m.orgs...) {
		m.roots = append(m.roots, storedGroup(c, root, func(r *domain.GroupRecord) { r.OrganizationID = org }))
		m.subs = append(m.subs, storedGroup(c, sub, func(r *domain.GroupRecord) { r.OrganizationID = org }))
	}
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	m.task, m.place = task, "inbox"
	return m
}

// group returns the task's group and its root group, the zero Group for
// Inbox.
func (m *originModel) group() (group, parent domain.Group) {
	switch m.place {
	case "root":
		return m.roots[m.root], domain.Group{}
	case "sub":
		return m.subs[m.sub], m.roots[m.root]
	}
	return domain.Group{}, domain.Group{}
}

// wantEffective is the model's effective organization, computed without
// the domain's code: the explicit one, else the group's, else the root
// group's for a subgroup, else personal.
func (m *originModel) wantEffective() domain.OrganizationID {
	if o := m.task.Organization(); o.Assignment == domain.AssignmentExplicit {
		return o.ID
	}
	group, parent := m.group()
	if !group.Record().OrganizationID.IsZero() {
		return group.Record().OrganizationID
	}
	return parent.Record().OrganizationID
}

// create draws how the task was made: typed, collected from a source,
// summarized from nothing it names, or with no creation edge at all, as
// in a store this build did not write.
func (m *originModel) create(t *rapid.T) {
	switch rapid.SampledFrom([]string{"typed", "collected", "unattributed", "none"}).Draw(t, "creation") {
	case "typed":
		m.edges, m.hasCreation, m.typed = append(m.edges, m.kit.typedCreation), true, true
	case "collected":
		m.edges, m.hasCreation = append(m.edges, m.kit.collectedCreation), true
		m.evidence = append(m.evidence, m.drawOrigin(t))
	case "unattributed":
		m.edges, m.hasCreation, m.unattributed = append(m.edges, m.kit.unattributedCreation), true, true
	}
}

func (m *originModel) drawOrigin(t *rapid.T) domain.Origin {
	switch rapid.IntRange(0, 2).Draw(t, "scope") {
	case 0:
		return domain.PersonalOrigin()
	case 1:
		return domain.UnknownOrigin()
	}
	return domain.OrganizationOrigin(rapid.SampledFrom(m.orgs).Draw(t, "origin"))
}

// step applies one drawn action and returns its name and, for a move,
// the place it moved the task to.
func (m *originModel) step(t *rapid.T) (action, place string) {
	m.at = m.at.Add(time.Minute)
	owner := m.task.Record().CreatedBy
	var err error
	action = rapid.SampledFrom([]string{"capture", "type", "derive", "move", "assign", "reset", "regroup", "allow"}).Draw(t, "action")
	switch action {
	case "capture":
		m.edges = append(m.edges, m.kit.copied)
		m.evidence = append(m.evidence, m.drawOrigin(t))
	case "type":
		f := rapid.SampledFrom(domain.OverrideFields()).Draw(t, "field")
		m.overrides = append(m.overrides, m.overrideOf[f])
		m.typed = m.typed || f == "title" || f == "excerpt" || f == "details"
	case "derive":
		edge := rapid.SampledFrom([]domain.ProvenanceEdge{m.kit.derived, m.kit.summarized}).Draw(t, "edge")
		m.edges, m.unattributed = append(m.edges, edge), true
	case "move":
		m.place = rapid.SampledFrom([]string{"inbox", "root", "sub"}).Draw(t, "place")
		group, parent := m.group()
		m.task, _, err = m.task.Move(group, parent, "V", m.at, owner)
		m.overrides = append(m.overrides, m.overrideOf["group_id"])
	case "assign":
		id := rapid.SampledFrom(append([]domain.OrganizationID{{}}, m.orgs...)).Draw(t, "explicit")
		m.task, _, err = m.task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: id}, m.at, owner)
		m.edges = append(m.edges, m.kit.assigned)
		m.overrides = append(m.overrides, m.overrideOf[domain.FieldOrganization])
	case "reset":
		m.task, _, err = m.task.AssignOrganization(domain.Inherited(), m.at, owner)
		m.edges = append(m.edges, m.kit.assigned)
	case "regroup":
		m.root = rapid.IntRange(0, len(m.roots)-1).Draw(t, "root organization")
		m.sub = rapid.IntRange(0, len(m.subs)-1).Draw(t, "sub organization")
	case "allow":
		org := rapid.SampledFrom(m.orgs).Draw(t, "org")
		m.allows[org] = !m.allows[org]
	}
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return action, m.place
}

// observation is what the machine sees after a step: the note as the
// domain routes it, the effective organization and the origins the model
// expects, whether some content is not attributed, each organization
// key's answer after the step and before it, and the personal channel's
// answer.
type observation struct {
	action, place string
	inherited     bool
	note          domain.NoteOrigins
	want          domain.OrganizationID
	wantOrigins   domain.OriginSet
	unattributed  bool
	eligible      map[domain.OrganizationID]bool
	before        map[domain.OrganizationID]bool
	channel       bool
	allows        map[domain.OrganizationID]bool
}

// foreign reports whether the note has an origin other than the
// organization's own.
func (ob observation) foreign(o domain.OrganizationID) bool {
	return slices.ContainsFunc(ob.note.Origins.Origins(), func(x domain.Origin) bool { return x != domain.OrganizationOrigin(o) })
}

// typedNote is the note of a task with typed content and the evidence
// given.
func typedNote(effective domain.OrganizationID, evidence ...domain.Origin) domain.NoteOrigins {
	return domain.TaskOrigins(effective, domain.TaskContent{Typed: true, Evidence: evidence})
}

// capturedNote is the note of a task whose content all came from the
// evidence given.
func capturedNote(effective domain.OrganizationID, evidence ...domain.Origin) domain.NoteOrigins {
	return domain.TaskOrigins(effective, domain.TaskContent{Evidence: evidence})
}

// originProperty is one of the owner's hard rules: holds returns "" when
// the observation keeps it, else what broke it. Each property is checked
// on its own, so a mutant that breaks one rule fails that rule by name.
type originProperty struct {
	name  string
	holds func(ob observation) string
}

func originProperties() []originProperty {
	return []originProperty{
		{"a general key takes every note", generalKeyTakesEveryNote},
		{"an organization key needs the note's effective organization", keyNeedsTheEffectiveOrganization},
		{"a personal note is no organization's", personalNoteIsNoOrganizations},
		{"another organization's origin refuses the key", foreignOrganizationRefusesTheKey},
		{"personal or unknown content refuses an organization key", personalContentRefusesTheKey},
		{"an organization key takes a note wholly its own", keyTakesItsOwnNote},
		{"personal_sources_allowed decides personal channels only", settingDecidesChannelsOnly},
		{"an assignment or a move routes at once", routingFollowsAtOnce},
		{"the origins are what the provenance attributes", originsFollowProvenance},
		{"unattributed content refuses every organization key", unattributedRefusesTheKey},
	}
}

func originsFollowProvenance(ob observation) string {
	if got, want := ob.note.Origins.Origins(), ob.wantOrigins.Origins(); !slices.Equal(got, want) {
		return "the origins are " + fmtOrigins(got) + ", want " + fmtOrigins(want)
	}
	return ""
}

func fmtOrigins(origins []domain.Origin) string {
	out := make([]string, 0, len(origins))
	for _, o := range origins {
		out = append(out, string(o.Scope)+":"+o.Organization.String())
	}
	return "[" + strings.Join(out, " ") + "]"
}

func unattributedRefusesTheKey(ob observation) string {
	for o, ok := range ob.eligible {
		if ok && ob.unattributed {
			return o.String() + "'s key took content its provenance does not attribute"
		}
	}
	return ""
}

func generalKeyTakesEveryNote(ob observation) string {
	if !ob.note.GeneralKeyEligible() {
		return "refused"
	}
	return ""
}

func keyNeedsTheEffectiveOrganization(ob observation) string {
	for o, ok := range ob.eligible {
		if ok && (ob.note.Effective != o || ob.want != o) {
			return o.String() + "'s key took a note of " + ob.want.String()
		}
	}
	return ""
}

func personalNoteIsNoOrganizations(ob observation) string {
	for o, ok := range ob.eligible {
		if ok && ob.want.IsZero() {
			return o.String() + "'s key took a personal note"
		}
	}
	return ""
}

func foreignOrganizationRefusesTheKey(ob observation) string {
	for o, ok := range ob.eligible {
		if ok && slices.ContainsFunc(ob.note.Origins.Origins(), func(x domain.Origin) bool {
			return x.Scope == domain.OriginOrganization && x.Organization != o
		}) {
			return o.String() + "'s key took content of another organization"
		}
	}
	return ""
}

func personalContentRefusesTheKey(ob observation) string {
	for o, ok := range ob.eligible {
		if ok && slices.ContainsFunc(ob.note.Origins.Origins(), func(x domain.Origin) bool { return x.Scope != domain.OriginOrganization }) {
			return o.String() + "'s key took personal or unknown content"
		}
	}
	return ""
}

func keyTakesItsOwnNote(ob observation) string {
	for o, ok := range ob.eligible {
		if !ok && ob.want == o && len(ob.note.Origins.Origins()) > 0 && !ob.foreign(o) {
			return o.String() + "'s key refused its own note"
		}
	}
	return ""
}

func settingDecidesChannelsOnly(ob observation) string {
	want := len(ob.note.Origins.Origins()) > 0
	for _, x := range ob.note.Origins.Origins() {
		want = want && (x.Scope == domain.OriginPersonal || x.Scope == domain.OriginOrganization && ob.allows[x.Organization])
	}
	if ob.channel != want {
		return "a personal channel took the content: " + strconv.FormatBool(ob.channel)
	}
	if ob.action == "allow" && !maps.Equal(ob.eligible, ob.before) {
		return "a change of the setting changed an organization key's answer"
	}
	return ""
}

func routingFollowsAtOnce(ob observation) string {
	if ob.note.Effective != ob.want {
		return "the effective organization is " + ob.note.Effective.String() + ", want " + ob.want.String()
	}
	if ob.action != "move" || ob.place != "inbox" || !ob.inherited {
		return ""
	}
	for o, ok := range ob.eligible {
		if ok {
			return o.String() + "'s key kept a note moved to Inbox"
		}
	}
	return ""
}

// observe routes the task as it is after the step.
func (m *originModel) observe(t *rapid.T, action, place string, before map[domain.OrganizationID]bool) observation {
	group, parent := m.group()
	effective, err := m.task.EffectiveOrganization(group, parent)
	if err != nil {
		t.Fatalf("%v", err)
	}
	note := domain.TaskOrigins(effective, domain.ContentOf(m.edges, m.overrides, m.evidence))
	want := m.wantEffective()
	origins := slices.Clone(m.evidence)
	switch {
	case !m.typed:
	case want.IsZero():
		origins = append(origins, domain.PersonalOrigin())
	default:
		origins = append(origins, domain.OrganizationOrigin(want))
	}
	unattributed := !m.hasCreation || m.unattributed
	if unattributed {
		origins = append(origins, domain.UnknownOrigin())
	}
	ob := observation{
		action: action, place: place, inherited: m.task.Organization() == domain.Inherited(),
		note: note, want: want, wantOrigins: domain.NewOriginSet(origins...), unattributed: unattributed,
		eligible: map[domain.OrganizationID]bool{}, before: before,
		channel: note.Origins.PersonalChannelEligible(func(id domain.OrganizationID) bool { return m.allows[id] }),
		allows:  maps.Clone(m.allows),
	}
	for _, o := range m.orgs {
		ob.eligible[o] = note.OrganizationKeyEligible(o)
	}
	if note.Origins.Mixed() != (len(note.Origins.Origins()) > 1) {
		t.Fatalf("mixed is not more than one origin: %+v", note)
	}
	return ob
}

func TestOriginMachine(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	base := newOriginModel(c)
	rapid.Check(t, func(t *rapid.T) {
		m := *base
		m.allows = map[domain.OrganizationID]bool{}
		m.evidence, m.edges, m.overrides = nil, nil, nil
		m.create(t)
		before := m.observe(t, "", m.place, nil).eligible
		for i := range rapid.IntRange(1, 12).Draw(t, "steps") {
			action, place := m.step(t)
			ob := m.observe(t, action, place, before)
			for _, p := range originProperties() {
				if broke := p.holds(ob); broke != "" {
					t.Fatalf("step %d, %s: %s: %s for %+v", i, action, p.name, broke, ob.note)
				}
			}
			before = ob.eligible
		}
	})
}
