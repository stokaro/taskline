package application_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// TestCorruptResultsAreNotReplayed: a receipt whose result this build
// cannot read is corrupt, whatever entity it carries.
func TestCorruptResultsAreNotReplayed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	org := e.createOrg("Acme").ID()
	k := e.collect(e.addSource(org, domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	k.ok(run{})
	proposal := k.pending("a")
	contact := application.CreateContact{Workspace: e.ws, Key: e.key(), ID: e.contactID(), DisplayName: "Ada Synthetic"}
	channel := application.AddChannel{
		Workspace: e.ws, Key: e.key(), ID: e.channelID(), Name: "work-bot", Kind: domain.ChannelTelegram,
	}
	credential := application.AddCredential{
		Workspace: e.ws, Key: e.key(), Name: "Team key", Provider: domain.ProviderAnthropic, Models: []string{"m"},
		Endpoints: []string{"https://api.example.com"}, Secret: []byte(keyMaterial),
	}
	source := application.AddSource{
		Workspace: e.ws, Key: e.key(), Organization: org, Provider: "github", Account: "314", Resources: []string{"example/first"},
		Engine: domain.EngineAPI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	}
	dismiss := application.DismissProposal{
		Workspace: e.ws, Key: e.key(), ID: proposal.ID(), ExpectedRevision: proposal.Revision(),
	}
	organization := application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "Beta"}
	type command func() (application.MutationResult, error)
	for name, tc := range map[string]struct {
		run   command
		edits []func(map[string]any)
	}{
		"contact": {
			func() (application.MutationResult, error) { return e.svc.CreateContact(t.Context(), e.actor, contact) },
			[]func(map[string]any){func(m map[string]any) { m["mood"] = 1 }, func(m map[string]any) { m["id"] = "none" }},
		},
		"channel": {
			func() (application.MutationResult, error) { return e.svc.AddChannel(t.Context(), e.actor, channel) },
			[]func(map[string]any){func(m map[string]any) { m["mood"] = 1 }},
		},
		"credential": {
			func() (application.MutationResult, error) {
				return e.svc.AddCredential(t.Context(), e.actor, credential)
			},
			[]func(map[string]any){func(m map[string]any) { m["mood"] = 1 }},
		},
		"source": {
			func() (application.MutationResult, error) { return e.svc.AddSource(t.Context(), e.actor, source) },
			[]func(map[string]any){func(m map[string]any) { m["mood"] = 1 }, func(m map[string]any) { m["id"] = "none" }},
		},
		"proposal": {
			func() (application.MutationResult, error) {
				return e.svc.DismissProposal(t.Context(), e.actor, dismiss)
			},
			[]func(map[string]any){
				func(m map[string]any) { m["mood"] = 1 }, func(m map[string]any) { m["evidence_id"] = "none" },
				func(m map[string]any) { m["revision"] = 0 },
			},
		},
		"organization": {
			func() (application.MutationResult, error) {
				return e.svc.CreateOrganization(t.Context(), e.actor, organization)
			},
			[]func(map[string]any){func(m map[string]any) { m["mood"] = 1 }},
		},
	} {
		first, err := tc.run()
		c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
		for _, edit := range tc.edits {
			saved := e.store.snapshot()
			e.corruptReceipt(first.CommandType, edit)
			_, err = tc.run()
			c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
			c.Check(err, qt.ErrorMatches, "decode the (source )?receipt result: .*", qt.Commentf("%s", name))
			e.store.mu.Lock()
			e.store.state = saved
			e.store.mu.Unlock()
		}
		again, err := tc.run()
		c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
		c.Check(again.Replayed, qt.IsTrue, qt.Commentf("%s", name))
	}
}

func TestCheckEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	held := e.collectIssues(issue("1", 1)).evidence("1")
	c.Assert(application.CheckEvidence(held), qt.IsNil)
	for want, edit := range map[string]func(*application.Evidence){
		"the evidence ID, its workspace or its connection is missing": func(ev *application.Evidence) {
			ev.Connection = domain.SourceConnectionID{}
		},
		"the resource, the external ID or the version is missing": func(ev *application.Evidence) { ev.Version = "" },
		"the revision 0 or the generation 1 is below 1":           func(ev *application.Evidence) { ev.Revision, ev.Generation = 0, 1 },
		"the revision 1 or the generation 0 is below 1":           func(ev *application.Evidence) { ev.Generation = 0 },
		`unknown evidence state "lost"`:                           func(ev *application.Evidence) { ev.State = "lost" },
		`unknown acquisition engine "crystal ball"`:               func(ev *application.Evidence) { ev.Engine = "crystal ball" },
		"the fingerprint is not a SHA-256 in hex":                 func(ev *application.Evidence) { ev.Fingerprint = "0" },
		"a time of the evidence is missing":                       func(ev *application.Evidence) { ev.ObservedAt = time.Time{} },
	} {
		ev := held
		edit(&ev)
		c.Check(application.CheckEvidence(ev), qt.ErrorMatches, want)
	}
	unknown := held
	unknown.Origin.Scope = "mood"
	c.Check(application.CheckEvidence(unknown), qt.IsNotNil)
}

// TestEvidenceThatNoTaskCanCite: evidence that the store does not hold
// whole makes no task, and the failure is one of the core, not of the
// caller's input.
func TestEvidenceThatNoTaskCanCite(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*application.Evidence)
		want string
	}{
		"no time": {
			func(ev *application.Evidence) { ev.ObservedAt = time.Time{} }, "record the source origin of evidence .*: the capture time is missing",
		},
		"no address": {func(ev *application.Evidence) { ev.URL = "https://" }, "link to its source task .*: target: .*"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			k := e.collectIssues(issue("1", 1))
			p := k.pending("1")
			e.store.mu.Lock()
			ev := e.store.state.collection.evidence[p.Evidence()]
			tc.edit(&ev)
			e.store.state.collection.evidence[p.Evidence()] = ev
			e.store.mu.Unlock()
			_, err := e.accept(p)
			c.Assert(err, qt.ErrorMatches, tc.want)
			c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
		})
	}
}

func TestCredentialRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	c.Assert((&application.CredentialUnavailableError{Reason: "paused"}).Error(), qt.Equals, "the credential is unavailable: paused")
	c.Assert((&application.CredentialUnavailableError{Reason: "paused", Until: at}).Error(), qt.Equals,
		"the credential is unavailable: paused until 2026-12-01T08:00:00Z")

	e := newCredEnv(c)
	add := func(secret string, principal domain.PrincipalID) error {
		_, err := e.svc.AddCredential(t.Context(), e.actor, application.AddCredential{
			Workspace: e.ws, Key: e.key(), Name: "Team key", Provider: domain.ProviderAnthropic, Principal: principal,
			Models: []string{"m"}, Endpoints: []string{"https://api.example.com"}, Secret: []byte(secret),
		})
		return err
	}
	c.Assert(add(strings.Repeat("k", application.MaxCredentialKeyLength), domain.PrincipalID{}), qt.IsNil)
	c.Assert(add(strings.Repeat("k", application.MaxCredentialKeyLength+1), domain.PrincipalID{}), qt.ErrorMatches,
		"secret: the key holds [0-9]+ bytes; the limit is [0-9]+.*")
	assertField(c, add(keyMaterial, e.principal()), "principal_id", domain.ReasonInvalidValue)

	m := e.mustAdd()
	run, err := e.svc.StartInferenceRun(t.Context(), e.ws, application.NewRun{
		Purpose: domain.PurposeAnalysis, MaxAttempts: 4, MaxTokens: 1000, Duration: time.Hour,
	})
	c.Assert(err, qt.IsNil)
	reserve := func(revision domain.Revision) error {
		_, reserveErr := e.svc.ReserveAttempt(t.Context(), e.ws, application.AttemptRequest{
			Run: run.ID(), Credential: m.Control.ID(), Tokens: 100, EligibilityRevision: revision,
		})
		return reserveErr
	}
	c.Assert(reserve(2), qt.ErrorIs, application.ErrAnalysisStale)
	c.Assert(reserve(1), qt.IsNil)

	standings, err := e.svc.CredentialStandings(t.Context(), e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(standings, qt.HasLen, 2)
	e.store.mu.Lock()
	delete(e.store.state.routing.credentials, m.Control.ID())
	e.store.mu.Unlock()
	_, err = e.svc.CredentialStandings(t.Context(), e.ws)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.ErrorMatches, "the credential "+m.Control.ID().String()+" has no eligibility")
}

// TestLinksWithoutRoomSpread: a link that has no key left between its
// neighbors gives all of them new ones.
func TestLinksWithoutRoomSpread(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task().ID()
	first, _, err := e.addLink(task, "https://example.com/1", nil)
	c.Assert(err, qt.IsNil)
	second, _, err := e.addLink(task, "https://example.com/2", nil)
	c.Assert(err, qt.IsNil)
	e.store.mu.Lock()
	links := e.store.state.links
	low := domain.SortKey(strings.Repeat("V", domain.MaxSortKeyLength))
	links[first] = links[first].Placed(low, e.now())
	links[second] = links[second].Placed(low[:len(low)-1]+"W", e.now())
	e.store.mu.Unlock()
	one := 1
	_, _, err = e.addLink(task, "https://example.com/3", &one)
	c.Assert(err, qt.IsNil)
	c.Assert(targets(e.detail(task)), qt.DeepEquals, []string{
		"https://example.com/1", "https://example.com/3", "https://example.com/2",
	})
	c.Assert(e.store.snapshot().links[first].SortKey(), qt.Not(qt.Equals), low)

	other := e.create("Another").Task()
	_, err = e.svc.UpdateTaskLink(t.Context(), e.actor, application.UpdateTaskLink{
		Workspace: e.ws, Key: e.key(), Task: other.ID(), ID: first, ExpectedRevision: other.Revision(), Label: domain.Set("One"),
	})
	c.Assert(err, qt.ErrorMatches, "id: the task has no link "+first.String()+".*")
}

func TestDeadlineEvidenceNamesOneDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	id, err := domain.EvidenceIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	pinned := due("2026-12-12")
	pinned.Pinned = domain.Set(true)
	const unnamed, unrelated = ".*an evidence ID and revision are required.*", ".*set only the verified deadline.*"
	first := domain.EvidenceRef{Evidence: id, Revision: 1}
	for name, tc := range map[string]struct {
		patch domain.TaskPatch
		ref   domain.EvidenceRef
		want  string
	}{
		"no evidence":       {due("2026-12-12"), domain.EvidenceRef{Revision: 1}, unnamed},
		"no revision":       {due("2026-12-12"), domain.EvidenceRef{Evidence: id}, unnamed},
		"another field":     {pinned, first, unrelated},
		"no deadline":       {domain.TaskPatch{Pinned: domain.Set(true)}, first, unrelated},
		"a cleared one":     {domain.TaskPatch{Deadline: domain.Clear[domain.DeadlineInput]()}, first, unrelated},
		"the last revision": {due("2026-12-12"), first, ".*read the current linked source conflict again.*"},
	} {
		_, err = e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
			Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Patch: tc.patch, DeadlineEvidence: &tc.ref,
		})
		c.Check(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", name))
	}
}

func TestListSnoozedTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("Open")
	snoozed := e.create("Snoozed").Task()
	e.mustSnooze(snoozed.ID(), e.now().Add(time.Hour))
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, SnoozedOnly: true})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].Task.ID() == snoozed.ID(), qt.IsTrue)
	c.Assert(page.Tasks[0].Reminders, qt.HasLen, 1)
}
