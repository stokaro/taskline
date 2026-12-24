package application_test

import (
	"fmt"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

const triage = "triage"

// flowEnv is an environment with a source collection and a rule of it.
type flowEnv struct {
	*env
	k *collection
}

func newFlowEnv(c *qt.C) *flowEnv {
	c.Helper()
	e := newEnv(c)
	return &flowEnv{env: e, k: e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})}
}

func triageFixture() flows.Event {
	return flows.Event{ID: "fixture-event", Evidence: "fixture-item", Connection: "synthetic", Resource: "synthetic", Title: "Fixture"}
}

// triageRule is a version of the rule: it ignores what the title says is
// noise and has the effect on everything else.
func triageRule(version int64, effect flows.Operation) string {
	value := ""
	if effect == flows.Group {
		value = `,"value":"releases"`
	}
	return fmt.Sprintf(`{"schema":1,"id":%q,"version":%d,"start":"noise","permissions":[%q],"steps":[
		{"id":"noise","op":%q,"field":"title","value":"noise","next":"skip","else":"effect"},
		{"id":"skip","op":%q},{"id":"effect","op":%q%s}]}`, triage, version, effect, flows.Contain, flows.Ignore, effect, value)
}

func (e *flowEnv) command(version int64, expected domain.Revision) application.FlowCommand {
	return application.FlowCommand{Workspace: e.ws, Key: e.key(), ID: triage, Expected: expected, Version: version}
}

func (e *flowEnv) flow(res application.MutationResult, err error) application.FlowEntity {
	e.c.Helper()
	e.c.Assert(err, qt.IsNil)
	entity, ok := res.Entity.(application.FlowEntity)
	e.c.Assert(ok, qt.IsTrue)
	return entity
}

func (e *flowEnv) define(version int64, expected domain.Revision, effect flows.Operation) application.FlowEntity {
	e.c.Helper()
	return e.flow(e.svc.DefineFlow(e.c.Context(), e.actor, e.command(version, expected), triageRule(version, effect), triageFixture()))
}

func (e *flowEnv) shadow(version int64, expected domain.Revision, evidence domain.EvidenceID) application.FlowEntity {
	e.c.Helper()
	return e.flow(e.svc.ShadowFlow(e.c.Context(), e.actor, e.command(version, expected), evidence))
}

func (e *flowEnv) activate(version int64, expected domain.Revision) application.FlowEntity {
	e.c.Helper()
	return e.flow(e.svc.ActivateFlow(e.c.Context(), e.actor, e.command(version, expected)))
}

// active defines, replays and activates the first version of the rule.
func (e *flowEnv) active(effect flows.Operation) {
	e.c.Helper()
	e.k.put("first", "Check the release", 1)
	e.k.ok(run{})
	e.define(1, 0, effect)
	e.shadow(1, 1, e.k.evidence("first").ID)
	e.activate(1, 2)
}

func (e *flowEnv) runs(limit int) []application.FlowEvaluation {
	e.c.Helper()
	runs, err := e.svc.ListFlowEvaluations(e.c.Context(), e.actor, e.ws, triage, limit)
	e.c.Assert(err, qt.IsNil)
	return runs
}

// TestFlowIsActiveAfterItsFixtureAndItsShadowRun follows a rule through
// its two versions and back to the first one.
func TestFlowIsActiveAfterItsFixtureAndItsShadowRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.k.put("first", "Check the release", 1)
	e.k.ok(run{})
	evidence := e.k.evidence("first").ID

	draft := e.define(1, 0, flows.Propose)
	c.Assert(draft.Revision, qt.Equals, domain.Revision(1))
	c.Assert([]int64{draft.Latest, draft.Active, draft.Previous}, qt.DeepEquals, []int64{1, 0, 0})
	c.Assert(draft.Proof.Event, qt.Equals, "fixture-event")
	_, err := e.svc.ActivateFlow(t.Context(), e.actor, e.command(1, 1))
	c.Assert(err, qt.ErrorMatches, ".*needs a successful shadow run.*")
	got, err := e.svc.GetFlow(t.Context(), e.actor, e.ws, triage, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, draft)

	shadow := e.shadow(1, 1, evidence)
	c.Assert(shadow.Revision, qt.Equals, domain.Revision(2))
	c.Assert(shadow.Proof.Evidence, qt.Equals, evidence.String())
	c.Assert(shadow.Proof.Event, qt.Equals, evidence.String()+":1")
	c.Assert(shadow.Proof.Effect, qt.Equals, flows.Propose)
	c.Assert(shadow.Proof.Resource, qt.Equals, sourceResource)
	first := e.activate(1, 2)
	c.Assert([]int64{first.Active, first.Previous}, qt.DeepEquals, []int64{1, 0})
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: application.KindFlow, ID: first.RecordID, Before: 2, After: 3, Fields: []string{"version"}},
	})

	e.define(2, 3, flows.Refresh)
	_, err = e.svc.ShadowFlow(t.Context(), e.actor, e.command(2, 3), evidence)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	e.shadow(2, 4, evidence)
	second := e.activate(2, 5)
	c.Assert([]int64{second.Latest, second.Active, second.Previous}, qt.DeepEquals, []int64{2, 2, 1})
	again := e.activate(2, 6)
	c.Assert([]int64{again.Active, again.Previous}, qt.DeepEquals, []int64{2, 1}, qt.Commentf("the version was active already"))
	c.Assert(again.Revision, qt.Equals, domain.Revision(7))

	rollback := e.command(1, 7)
	back := e.flow(e.svc.ActivateFlow(t.Context(), e.actor, rollback))
	c.Assert([]int64{back.Latest, back.Active, back.Previous}, qt.DeepEquals, []int64{2, 1, 2})
	replayed, err := e.svc.ActivateFlow(t.Context(), e.actor, rollback)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(e.flow(replayed, nil), qt.DeepEquals, back)
	old, err := e.svc.GetFlow(t.Context(), e.actor, e.ws, triage, 1)
	c.Assert(err, qt.IsNil)
	c.Assert(old, qt.DeepEquals, back)
	c.Assert(e.runs(0), qt.HasLen, 0, qt.Commentf("a shadow run is no evaluation"))
}

func TestFlowCommandsRefuse(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.k.put("first", "Check the release", 1)
	e.k.ok(run{})
	evidence := e.k.evidence("first").ID
	e.define(1, 0, flows.Propose)
	define := func(cmd application.FlowCommand, definition string, fixture flows.Event) error {
		_, err := e.svc.DefineFlow(t.Context(), e.actor, cmd, definition, fixture)
		return err
	}
	rule := func(version int64) string { return triageRule(version, flows.Propose) }
	other := e.command(2, 1)
	other.ID = "another"
	noKey := e.command(2, 1)
	noKey.Key = domain.IdempotencyKey{}
	c.Check(define(e.command(2, 1), "{", triageFixture()), qt.ErrorMatches, "definition: .*")
	c.Check(define(other, rule(2), triageFixture()), qt.ErrorMatches, ".*must match the request.*")
	c.Check(define(e.command(3, 1), rule(2), triageFixture()), qt.ErrorMatches, ".*must match the request.*")
	c.Check(define(e.command(2, 1), rule(2), flows.Event{}), qt.ErrorMatches, "fixture: .*")
	c.Check(define(e.command(3, 1), rule(3), triageFixture()), qt.ErrorMatches, ".*the next immutable version.*")
	c.Check(define(e.command(1, 1), rule(1), triageFixture()), qt.ErrorMatches, ".*the next immutable version.*")
	c.Check(define(e.command(2, 0), rule(2), triageFixture()), qt.ErrorIs, application.ErrRevisionConflict)
	c.Check(define(e.command(2, -1), rule(2), triageFixture()), qt.ErrorIs, domain.ErrValidation)
	c.Check(define(noKey, rule(2), triageFixture()), qt.ErrorIs, domain.ErrValidation)

	shadow := func(cmd application.FlowCommand, id domain.EvidenceID) error {
		_, err := e.svc.ShadowFlow(t.Context(), e.actor, cmd, id)
		return err
	}
	unknown, err := domain.EvidenceIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	c.Check(shadow(e.command(1, 1), domain.EvidenceID{}), qt.ErrorMatches, "evidence_id: .*required.*")
	c.Check(shadow(e.command(1, 1), unknown), qt.ErrorIs, application.ErrNotFound)
	c.Check(shadow(e.command(2, 1), evidence), qt.ErrorIs, application.ErrNotFound)
	c.Check(shadow(e.command(0, 1), evidence), qt.ErrorIs, domain.ErrValidation)
	other.Expected, other.Version = 0, 1
	c.Check(shadow(other, evidence), qt.ErrorIs, application.ErrNotFound, qt.Commentf("only a definition makes a flow"))
	other.ID = "Not a name"
	c.Check(shadow(other, evidence), qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.ActivateFlow(t.Context(), e.actor, e.command(2, 1))
	c.Check(err, qt.ErrorIs, application.ErrNotFound)

	for _, tc := range []struct {
		ws      domain.WorkspaceID
		id      string
		version int64
		want    error
	}{
		{e.ws, "Not a name", 0, domain.ErrValidation},
		{e.ws, triage, -1, domain.ErrValidation},
		{domain.WorkspaceID{}, triage, 0, domain.ErrValidation},
		{e.ws, "another", 0, application.ErrNotFound},
		{e.ws, triage, 2, application.ErrNotFound},
	} {
		_, err = e.svc.GetFlow(t.Context(), e.actor, tc.ws, tc.id, tc.version)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%+v", tc))
	}
	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.GetFlow(t.Context(), stranger, e.ws, triage, 0)
	c.Check(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListFlowEvaluations(t.Context(), stranger, e.ws, triage, 0)
	c.Check(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListFlowEvaluations(t.Context(), e.actor, e.ws, "another", 0)
	c.Check(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListFlowEvaluations(t.Context(), e.actor, e.ws, "Not a name", 0)
	c.Check(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.ListFlowEvaluations(t.Context(), e.actor, domain.WorkspaceID{}, triage, 0)
	c.Check(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.ListFlowEvaluations(t.Context(), e.actor, e.ws, triage, -1)
	c.Check(err, qt.ErrorIs, domain.ErrValidation)
}

func TestShadowRunNeedsPresentEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.k.add(issue("1", 1))
	e.define(1, 0, flows.Propose)
	evidence := e.k.evidence("1").ID
	gone := issue("1", 2)
	gone.Deleted = true
	e.k.add(gone)
	_, err := e.svc.ShadowFlow(t.Context(), e.actor, e.command(1, 1), evidence)
	c.Assert(err, qt.ErrorMatches, ".*the source evidence is unavailable.*")
}

// TestShadowRunReadsAnExcerpt: a rule reads the first bytes of a long
// body, cut at a character.
func TestShadowRunReadsAnExcerpt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	long := issue("1", 1)
	long.Body = strings.Repeat("ж", 2500) + "tail"
	short := issue("2", 1)
	short.Body = "short tail"
	e.k.add(long, short)
	definition := fmt.Sprintf(`{"schema":1,"id":%q,"version":1,"start":"read","permissions":[%q],"steps":[
		{"id":"read","op":%q,"field":"excerpt","value":"tail","next":"skip","else":"effect"},
		{"id":"skip","op":%q},{"id":"effect","op":%q}]}`, triage, flows.Propose, flows.Contain, flows.Ignore, flows.Propose)
	e.flow(e.svc.DefineFlow(t.Context(), e.actor, e.command(1, 0), definition, triageFixture()))
	c.Assert(e.shadow(1, 1, e.k.evidence("1").ID).Proof.Effect, qt.Equals, flows.Propose, qt.Commentf("the tail is cut off"))
	c.Assert(e.shadow(1, 2, e.k.evidence("2").ID).Proof.Effect, qt.Equals, flows.Ignore)
}

// TestActiveFlowDecidesWhatIsProposed: an active rule sees every object
// that the scope collects, and what it ignores is no proposal.
func TestActiveFlowDecidesWhatIsProposed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.active(flows.Propose)
	c.Assert(e.runs(0), qt.HasLen, 0)
	e.k.put("second", "Review the notes", 11)
	e.k.put("third", "Only noise", 12)
	e.k.ok(run{})
	e.k.pending("second")
	_, proposed := e.k.proposal("third")
	c.Assert(proposed, qt.IsFalse)
	outcomes := map[domain.EvidenceID]application.FlowOutcome{}
	for _, r := range e.runs(0) {
		outcomes[r.Evidence] = r.Outcome
		c.Check(r.FlowID, qt.Equals, triage)
		c.Check(r.Version, qt.Equals, int64(1))
		c.Check(r.Proof.Resource, qt.Equals, sourceResource)
	}
	c.Assert(outcomes[e.k.evidence("second").ID], qt.Equals, application.FlowCapture)
	c.Assert(outcomes[e.k.evidence("third").ID], qt.Equals, application.FlowIgnored)
	c.Assert(e.runs(1), qt.HasLen, 1)

	// An object that asks for nothing any more is not evaluated.
	before := len(e.runs(0))
	e.k.source.Delete(sourceAccount, sourceResource, "second", minute(20))
	e.k.ok(run{})
	c.Assert(e.runs(0), qt.HasLen, before)
}

func TestActiveFlowGroupsProposals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.active(flows.Group)
	e.k.put("second", "Review the notes", 11)
	e.k.ok(run{})
	c.Assert(e.runs(1)[0].Outcome, qt.Equals, application.FlowGrouped)
	second := e.k.pending("second").ID()
	page, err := e.svc.ListProposals(t.Context(), e.actor, application.ListProposals{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Proposals, qt.HasLen, 2)
	for i := range page.Proposals {
		view := &page.Proposals[i]
		want := ""
		if view.Proposal.ID() == second {
			want = "releases"
		}
		c.Check(view.ReviewGroup, qt.Equals, want)
	}
}

// TestActiveFlowRefreshesItsScope: the rule asks for a refresh of a scope
// with a schedule once.
func TestActiveFlowRefreshesItsScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.active(flows.Refresh)
	next := 10
	outcome := func() application.FlowOutcome {
		c.Helper()
		next += 10
		id := fmt.Sprint("object-", next)
		e.k.put(id, "Review the notes", next)
		e.k.ok(run{})
		_, proposed := e.k.proposal(id)
		c.Assert(proposed, qt.IsFalse)
		return e.runs(1)[0].Outcome
	}
	c.Assert(outcome(), qt.Equals, application.FlowRefreshUnavailable)
	set := func(expected domain.Revision, enabled bool) {
		c.Helper()
		_, err := e.svc.SetSourceSchedule(t.Context(), e.actor.Principal, application.SetSourceSchedule{
			Workspace: e.ws, Connection: e.k.conn.ID(), Resource: sourceResource, ExpectedRevision: expected, Enabled: enabled,
			Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: schedule.MaxInterval}, Capability: domain.CapabilityDelta,
		})
		c.Assert(err, qt.IsNil)
	}
	set(0, false)
	c.Assert(outcome(), qt.Equals, application.FlowRefreshUnavailable)
	set(1, true)
	c.Assert(outcome(), qt.Equals, application.FlowRefreshRequested)
	c.Assert(outcome(), qt.Equals, application.FlowRefreshPending)
}

// TestActivationNeedsTheScopeOfItsShadowRun: a rule can only be active
// for the source scope that its shadow run read, while the connection
// still reads it, and a scope has one rule.
func TestActivationNeedsTheScopeOfItsShadowRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.active(flows.Propose)
	other := e.command(1, 0)
	other.ID = "another"
	definition := strings.Replace(triageRule(1, flows.Propose), `"id":"triage"`, `"id":"another"`, 1)
	e.flow(e.svc.DefineFlow(t.Context(), e.actor, other, definition, triageFixture()))
	other.Key, other.Expected = e.key(), 1
	e.flow(e.svc.ShadowFlow(t.Context(), e.actor, other, e.k.evidence("first").ID))
	other.Key, other.Expected = e.key(), 2
	_, err := e.svc.ActivateFlow(t.Context(), e.actor, other)
	c.Assert(err, qt.ErrorMatches, ".*already has a selected flow.*")

	e.editFlow(func(v *application.FlowVersion) { v.Shadow.Resource = "" })
	_, err = e.svc.ActivateFlow(t.Context(), e.actor, e.command(1, 3))
	c.Assert(err, qt.ErrorMatches, ".*replay the version against its source scope.*")
	e.editFlow(func(v *application.FlowVersion) { v.Shadow.Resource = "acme/api" })
	_, err = e.svc.ActivateFlow(t.Context(), e.actor, e.command(1, 3))
	c.Assert(err, qt.ErrorMatches, ".*no longer configured.*")
	missing, err := domain.SourceConnectionIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	e.editFlow(func(v *application.FlowVersion) { v.Shadow.Connection = missing.String() })
	_, err = e.svc.ActivateFlow(t.Context(), e.actor, e.command(1, 3))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// editFlow edits the stored first version of the rule.
func (e *flowEnv) editFlow(edit func(*application.FlowVersion)) {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	key := flowVersionKey(e.ws, triage, 1)
	v := e.store.state.flowVersions[key]
	edit(&v)
	e.store.state.flowVersions[key] = v
}

func TestStoredFlowVersionMatchesItsProofs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	e.active(flows.Propose)
	held := e.store.snapshot().flowVersions[flowVersionKey(e.ws, triage, 1)]
	_, err := held.Rule()
	c.Assert(err, qt.IsNil)
	draft := held
	draft.Shadow = flows.Proof{Version: 7}
	_, err = draft.Rule()
	c.Assert(err, qt.IsNil, qt.Commentf("a version without a shadow run"))
	for name, edit := range map[string]func(*application.FlowVersion){
		"a definition that is no rule": func(v *application.FlowVersion) { v.Definition = "{}" },
		"another ID":                   func(v *application.FlowVersion) { v.ID = "another" },
		"another version":              func(v *application.FlowVersion) { v.Version = 2 },
		"a fixture of another version": func(v *application.FlowVersion) { v.Fixture.Version = 2 },
		"a fixture of another rule":    func(v *application.FlowVersion) { v.Fixture.RuleHash = "0" },
		"a shadow of another version":  func(v *application.FlowVersion) { v.Shadow.Version = 2 },
		"a shadow of another rule":     func(v *application.FlowVersion) { v.Shadow.RuleHash = "0" },
	} {
		v := held
		edit(&v)
		_, err = v.Rule()
		c.Check(err, qt.IsNotNil, qt.Commentf("%s", name))
	}

	// The collection refuses a page rather than run a rule that does not
	// match its proofs, and a shadow run refuses it too.
	e.editFlow(func(v *application.FlowVersion) { v.Fixture.RuleHash = "0" })
	_, err = e.svc.ShadowFlow(t.Context(), e.actor, e.command(1, 3), e.k.evidence("first").ID)
	c.Assert(err, qt.ErrorMatches, ".*disagree.*")
	e.k.put("second", "Review the notes", 11)
	c.Assert(e.k.scan(run{}).err, qt.ErrorMatches, ".*disagree.*")
}

func TestReplayedFlowResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	cmd := e.command(1, 0)
	replay := func() (application.MutationResult, error) {
		return e.svc.DefineFlow(t.Context(), e.actor, cmd, triageRule(1, flows.Propose), triageFixture())
	}
	first := e.flow(replay())
	c.Assert(e.flow(replay()), qt.DeepEquals, first)
	for name, edit := range map[string]func(map[string]any){
		"an unknown member":          func(m map[string]any) { m["mood"] = 1 },
		"no record ID":               func(m map[string]any) { m["record_id"] = "none" },
		"no flow ID":                 func(m map[string]any) { m["flow_id"] = "Not a name" },
		"no revision":                func(m map[string]any) { m["revision"] = 0 },
		"no version":                 func(m map[string]any) { m["latest_version"] = 0 },
		"active below none":          func(m map[string]any) { m["active_version"] = -1 },
		"active above the latest":    func(m map[string]any) { m["active_version"] = 2 },
		"previous below none":        func(m map[string]any) { m["previous_version"] = -1 },
		"previous above the latest":  func(m map[string]any) { m["previous_version"] = 2 },
		"the latest is active":       func(m map[string]any) { m["active_version"] = 1 },
		"the latest is the previous": func(m map[string]any) { m["previous_version"] = 1 },
	} {
		saved := e.store.snapshot()
		e.corruptReceipt(application.CommandDefineFlow, edit)
		_, err := replay()
		if strings.HasPrefix(name, "the latest") {
			c.Check(err, qt.IsNil, qt.Commentf("%s", name))
		} else {
			c.Check(err, qt.IsNotNil, qt.Commentf("%s", name))
		}
		e.store.mu.Lock()
		e.store.state = saved
		e.store.mu.Unlock()
	}
}

func TestFlowOutcomes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(application.FlowOutcomes(), qt.HasLen, 7)
}
