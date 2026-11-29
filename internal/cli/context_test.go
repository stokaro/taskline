package cli_test

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeContexts serves the context methods over the tasks of a fake core
// and the groups of its fake group service, with one current context, a
// fixed activity, and fixed links and people on the card of one task. It
// parks with the domain's rules after the revision check, as the command
// layer does.
type fakeContexts struct {
	f *fakeCore
	g *fakeGroups

	mu      sync.Mutex
	current domain.ContextTarget
	recent  []application.Activity
	// related is the task whose card has links, deleted and contacts.
	related  domain.TaskID
	links    []domain.TaskLink
	deleted  []domain.TaskLinkID
	contacts []application.TaskContactSummary
	// resumed is the answer of context.recent.
	resumed []application.RecentContext
	parks   []application.ParkContext
	resumes []application.ResumeContext
	gets    []application.GetContext
}

func (x *fakeContexts) ParkContext(
	_ context.Context, _ application.Actor, cmd application.ParkContext,
) (application.MutationResult, error) {
	x.mu.Lock()
	x.parks = append(x.parks, cmd)
	x.mu.Unlock()
	at := epoch.Add(2 * time.Hour)
	if id := cmd.Target.Task(); !id.IsZero() {
		x.f.mu.Lock()
		defer x.f.mu.Unlock()
		return x.f.change(id, cmd.ExpectedRevision, application.CommandParkContext, func(t domain.Task) (domain.Task, bool, error) {
			next, fields, err := t.Park(cmd.Note, at, x.f.owner())
			return next, len(fields) > 0, err
		})
	}
	x.g.mu.Lock()
	defer x.g.mu.Unlock()
	return x.g.change(cmd.Target.Group(), cmd.ExpectedRevision, application.CommandParkContext,
		func(g domain.Group) (domain.Group, []string, error) { return g.Park(cmd.Note, at, x.g.by) })
}

func (x *fakeContexts) ResumeContext(
	_ context.Context, _ application.Actor, cmd application.ResumeContext,
) (application.MutationResult, error) {
	x.mu.Lock()
	x.resumes = append(x.resumes, cmd)
	x.mu.Unlock()
	e, err := x.entity(cmd.Target)
	if err != nil {
		return application.MutationResult{}, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	res := application.MutationResult{Outcome: application.OutcomeUnchanged, CommandType: application.CommandResumeContext, Entity: e}
	if x.current != cmd.Target {
		x.current, res.Outcome = cmd.Target, application.OutcomeApplied
	}
	return res, nil
}

func (x *fakeContexts) GetContext(
	_ context.Context, _ application.Actor, q application.GetContext,
) (application.ContextCard, bool, error) {
	x.mu.Lock()
	x.gets = append(x.gets, q)
	target, current, recent := q.Target, x.current, x.recent
	related, links, deleted, contacts := x.related, x.links, x.deleted, x.contacts
	x.mu.Unlock()
	if target.IsZero() {
		target = current
	}
	if target.IsZero() {
		return application.ContextCard{}, false, nil
	}
	e, err := x.entity(target)
	if err != nil {
		return application.ContextCard{}, false, err
	}
	card := application.ContextCard{Entity: e, Recent: recent}
	if target == current {
		card.Current, card.ResumedAt = true, epoch.Add(3*time.Hour)
	}
	if id := target.Task(); !id.IsZero() {
		card.NextTasks = x.next(id)
	}
	if target == domain.TaskContext(related) {
		card.Links, card.DeletedTargets, card.Contacts = links, deleted, contacts
	}
	return card, true, nil
}

// relate gives the card of the task with id a link to a page, a reference
// to a deleted task, and a person.
func (x *fakeContexts) relate(c *qt.C, id, deletedTask string) {
	c.Helper()
	task := must(c, id, domain.ParseTaskID)
	ws := x.f.workspaces[0]
	author := domain.Author{Principal: x.f.owner(), Kind: domain.ClientLocal}
	link := func(n int, kind domain.LinkKind, target, label string) domain.TaskLink {
		c.Helper()
		l, err := domain.CreateTaskLink(domain.NewTaskLink{
			ID: must(c, fakeID(c, 20+n), domain.ParseTaskLinkID), WorkspaceID: ws, TaskID: task, Kind: kind, Target: target,
			Label: label, SortKey: domain.SortKey("V" + strconv.Itoa(n)), Author: author, At: epoch,
		})
		c.Assert(err, qt.IsNil)
		return l
	}
	relation, err := domain.NewTaskContact(domain.TaskContactRecord{
		ID: must(c, fakeID(c, 30), domain.ParseTaskContactID), WorkspaceID: ws, TaskID: task,
		ContactID: must(c, fakeID(c, 31), domain.ParseContactID), Role: domain.RoleRequester, SortKey: "V", Author: author,
		CreatedAt: epoch,
	})
	c.Assert(err, qt.IsNil)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.related = task
	x.links = []domain.TaskLink{
		link(1, domain.LinkExternalURL, "https://example.test/contract", "Draft"),
		link(2, domain.LinkTaskReference, deletedTask, ""),
	}
	x.deleted = []domain.TaskLinkID{x.links[1].ID()}
	x.contacts = []application.TaskContactSummary{{Relation: relation, DisplayName: "Ivana Petrova"}}
}

func (x *fakeContexts) RecentContexts(
	_ context.Context, _ application.Actor, _ domain.WorkspaceID,
) ([]application.RecentContext, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.resumed, nil
}

// entity reads the task or the group of target.
func (x *fakeContexts) entity(target domain.ContextTarget) (application.Entity, error) {
	if id := target.Task(); !id.IsZero() {
		x.f.mu.Lock()
		defer x.f.mu.Unlock()
		i := slices.IndexFunc(x.f.tasks, func(t domain.Task) bool { return t.ID() == id })
		if i < 0 {
			return nil, application.ErrNotFound
		}
		return x.f.entity(x.f.tasks[i]), nil
	}
	x.g.mu.Lock()
	defer x.g.mu.Unlock()
	i := x.g.find(target.Group())
	if i < 0 {
		return nil, application.ErrNotFound
	}
	return x.g.entity(x.g.groups[i]), nil
}

// next returns the other tasks of the list of the task with id.
func (x *fakeContexts) next(id domain.TaskID) []application.TaskEntity {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	i := slices.IndexFunc(x.f.tasks, func(t domain.Task) bool { return t.ID() == id })
	var out []application.TaskEntity
	list := x.f.list(x.f.tasks[i].GroupID(), id)
	for j := range list {
		out = append(out, x.f.entity(list[j]))
	}
	return out
}

// contextHarness is the placement harness with the context methods: the
// organization Acme, the group Work of Acme with the subgroup Clients,
// and the group Home.
func contextHarness(c *qt.C) (*harness, *fakeCore, *fakeContexts) {
	c.Helper()
	h, f, g := placementHarness(c)
	x := &fakeContexts{f: f, g: g}
	f.ContextService = x
	return h, f, x
}

// TestContextTranscript runs the context commands through the protocol
// against the fake core and compares what a user sees with
// testdata/context.golden. Run it with -update after a deliberate change
// of the output.
func TestContextTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, x := contextHarness(c)
	work, clients := fakeID(c, 2), fakeID(c, 3)
	report := addTask(c, f, 1, "Draft report", domain.GroupID{})
	addTask(c, f, 2, "Call \u202eIvana", domain.GroupID{})
	contract := addTask(c, f, 3, "Renew contract", must(c, clients, domain.ParseGroupID))
	x.recent = []application.Activity{
		{
			At: epoch.Add(2 * time.Hour), CommandType: application.CommandParkContext, ClientKind: application.ClientMCP,
			ClientName: "codex-personal", Target: application.Affected{Kind: application.KindTask, ID: report, Revision: 2},
		},
		{
			At: epoch, CommandType: application.CommandCreateTask, ClientKind: application.ClientLocal,
			Target: application.Affected{Kind: application.KindTask, ID: report, Revision: 1},
		},
	}
	const missing = "7a1c0000-5555-4222-8333-444455556666"
	x.relate(c, contract, missing)
	reportEntity, err := x.entity(domain.TaskContext(must(c, report, domain.ParseTaskID)))
	c.Assert(err, qt.IsNil)
	workEntity, err := x.entity(domain.GroupContext(must(c, work, domain.ParseGroupID)))
	c.Assert(err, qt.IsNil)
	x.resumed = []application.RecentContext{
		{Entity: reportEntity, ResumedAt: epoch.Add(3 * time.Hour), Current: true},
		{Entity: workEntity, ResumedAt: epoch.Add(time.Hour)},
	}

	script := [][]string{
		{"context", "get"},
		{"context", "park", "--task", report, "Stopped", "at", "the", "totals;", "next:", "the", "March", "column"},
		{"context", "park", "--task", report, "--revision", "2", "Stopped at the totals; next: the March column"},
		{"context", "park", "--task", report, "--revision", "1", "Another note"},
		{"context", "get", "--task", report},
		{"context", "resume", "--task", report},
		{"context", "resume", "--task", report},
		{"context", "get"},
		{"context", "park", "--group", work, "Pick", "the", "venue"},
		{"context", "get", "--group", work},
		{"context", "get", "--group", clients},
		{"context", "get", "--task", contract},
		// Without --revision, a stored note that differs from the new
		// one is not replaced; the same note passes.
		{"context", "park", "--task", report, "Another", "note"},
		{"context", "park", "--task", report, "Stopped at the totals; next: the March column"},
		{"context", "park", "--task", report, "--clear"},
		{"context", "park", "--task", report, "--clear", "--force"},
		{"context", "park", "--task", report},
		{"context", "park", "--task", report, "--clear", "words"},
		{"context", "park", "Note"},
		{"context", "park", "--task", report, "--group", work, "Note"},
		{"context", "park", "--task", report, "--revision", "0", "Note"},
		{"context", "park", "--task", missing, "Note"},
		{"context", "get", "--task="},
		{"context", "get", "--task", missing},
		{"context", "get", "extra"},
		{"context", "resume"},
		{"context", "resume", "--group", missing},
		{"context", "recent"},
		{"context", "recent", "extra"},
	}
	matchGolden(c, "context.golden", h.transcript(script))

	x.mu.Lock()
	defer x.mu.Unlock()
	ws := f.workspaces[0]
	c.Assert(x.parks, qt.HasLen, 6)
	c.Assert([]any{x.parks[0].Workspace, x.parks[0].Target, x.parks[0].ExpectedRevision, x.parks[0].Note}, qt.CmpEquals(cmpIDs),
		[]any{
			ws, domain.TaskContext(must(c, report, domain.ParseTaskID)), domain.Revision(1),
			"Stopped at the totals; next: the March column",
		})
	c.Assert([]any{x.parks[3].Target, x.parks[3].ExpectedRevision, x.parks[3].Note}, qt.CmpEquals(cmpIDs),
		[]any{domain.GroupContext(must(c, work, domain.ParseGroupID)), domain.Revision(1), "Pick the venue"})
	c.Assert([]any{x.parks[4].Note, x.parks[4].ExpectedRevision}, qt.DeepEquals,
		[]any{"Stopped at the totals; next: the March column", domain.Revision(2)})
	c.Assert([]any{x.parks[5].Note, x.parks[5].ExpectedRevision}, qt.DeepEquals, []any{"", domain.Revision(2)})
	c.Assert(x.resumes, qt.HasLen, 3)
	c.Assert(x.resumes[0].Key, qt.Not(qt.Equals), x.resumes[1].Key, qt.Commentf("each command has its own key"))
	c.Assert(x.gets[0], qt.CmpEquals(cmpIDs), application.GetContext{Workspace: ws})
}

// cmpIDs compares the domain values a context command carries.
var cmpIDs = cmpopts.EquateComparable(domain.WorkspaceID{}, domain.ContextTarget{})

// TestContextNoteLines: the card shows each line of a note indented,
// takes a carriage return as a line break, so that a note cannot move the
// cursor back over the card, and escapes bidirectional formatting.
func TestContextNoteLines(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := contextHarness(c)
	report := addTask(c, f, 1, "Draft report", domain.GroupID{})
	h.lookedUp(1, "context", "park", "--task", report, "Line one\r\nline \u202etwo\rline three\n\tindented")

	got := h.ok("context", "get", "--task", report)
	c.Assert(got, qt.Contains, ":\n  Line one\n  line \\u202etwo\n  line three\n  \tindented\n\nNext tasks:\n")
}

// TestContextJSON: --json prints the card, the mutation results and an
// empty card as the protocol has them.
func TestContextJSON(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := contextHarness(c)
	report := addTask(c, f, 1, "Draft report", domain.GroupID{})

	c.Assert(h.ok("context", "get", "--json"), qt.Equals, "{}\n")
	c.Assert(h.ok("context", "recent"), qt.Equals,
		"nothing resumed yet; resume a task or a group with taskline context resume\n")
	c.Assert(h.ok("context", "recent", "--json"), qt.Equals, "{\n  \"contexts\": []\n}\n")
	parked := decode[ipc.MutationResult](c, h.lookedUp(1, "context", "park", "--json", "--task", report, "Next: totals"))
	c.Assert([]any{parked.Task.ResumeNote, parked.Task.Revision}, qt.DeepEquals, []any{"Next: totals", int64(2)})
	resumed := decode[ipc.MutationResult](c, h.ok("context", "resume", "--json", "--task", report))
	c.Assert(resumed.Outcome, qt.Equals, ipc.Outcome("applied"))
	card := decode[ipc.GetContextResult](c, h.ok("context", "get", "--json"))
	c.Assert([]any{card.Card.ID, card.Card.Current, card.Card.ResumeNote}, qt.DeepEquals, []any{report, true, "Next: totals"})
}
