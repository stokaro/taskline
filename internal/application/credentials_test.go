package application_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

const keyMaterial = "sk-test-credential-0123456789"

// memSecrets is a CredentialSecrets in memory that can be told to fail.
type memSecrets struct {
	mu         sync.Mutex
	values     map[string]string
	failPut    error
	failDelete map[string]bool
	failList   error
}

func (m *memSecrets) Put(_ context.Context, ref string, key []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPut != nil {
		return m.failPut
	}
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[ref] = string(key)
	return nil
}

func (m *memSecrets) Delete(_ context.Context, ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failDelete[ref] {
		return errors.New("the keychain is locked")
	}
	delete(m.values, ref)
	return nil
}

func (m *memSecrets) List(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failList != nil {
		return nil, m.failList
	}
	return slices.Sorted(maps.Keys(m.values)), nil
}

// refs returns the references that hold a value, sorted.
func (m *memSecrets) refs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.values))
}

type credEnv struct {
	*clientEnv
	secrets *memSecrets
}

func newCredEnv(c *qt.C) *credEnv {
	c.Helper()
	e := newClientEnv(c)
	sec := &memSecrets{}
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage, Tokens: e.tokens,
		Random: &counterReader{}, Version: version, BuildID: buildID, Publisher: e.hub, Secrets: sec,
	})
	c.Cleanup(e.svc.Close)
	return &credEnv{clientEnv: e, secrets: sec}
}

func (e *credEnv) add(actor application.Actor, org domain.OrganizationID) (application.ManagedCredential, error) {
	res, err := e.svc.AddCredential(e.c.Context(), actor, application.AddCredential{
		Workspace: e.ws, Key: e.key(), Name: "Team key", Provider: domain.ProviderAnthropic, Priority: 1,
		Organization: org, Models: []string{"m"}, Endpoints: []string{"https://api.example.com"},
		Secret: []byte(keyMaterial),
	})
	if err != nil {
		return application.ManagedCredential{}, err
	}
	return credentialOf(e.c, res.Entity), nil
}

func (e *credEnv) mustAdd() application.ManagedCredential {
	e.c.Helper()
	m, err := e.add(e.actor, domain.OrganizationID{})
	e.c.Assert(err, qt.IsNil)
	return m
}

type credentialChange func(context.Context, application.Actor, application.ChangeCredential) (application.MutationResult, error)

// change runs a change at the credential's revision and returns the
// credential as it left it.
func (e *credEnv) change(do credentialChange, m application.ManagedCredential, cmd application.ChangeCredential) (
	application.ManagedCredential, application.MutationResult, error,
) {
	e.c.Helper()
	cmd.Workspace, cmd.Key, cmd.ID, cmd.ExpectedRevision = e.ws, e.key(), m.Control.ID(), m.Control.Revision()
	res, err := do(e.c.Context(), e.actor, cmd)
	if err != nil {
		return application.ManagedCredential{}, res, err
	}
	return credentialOf(e.c, res.Entity), res, nil
}

func (e *credEnv) mustChange(
	do credentialChange, m application.ManagedCredential, cmd application.ChangeCredential,
) application.ManagedCredential {
	e.c.Helper()
	next, _, err := e.change(do, m, cmd)
	e.c.Assert(err, qt.IsNil)
	return next
}

func (e *credEnv) lease(id domain.CredentialID) (application.CredentialLease, error) {
	return e.svc.LeaseCredential(e.c.Context(), e.ws, id)
}

func (e *credEnv) outcome(id domain.CredentialID, o domain.CredentialOutcome) application.ManagedCredential {
	e.c.Helper()
	m, err := e.svc.RecordCredentialOutcome(e.c.Context(), e.ws, id, o)
	e.c.Assert(err, qt.IsNil)
	return m
}

// unavailable asserts that err refuses a lease for the reason.
func unavailable(c *qt.C, err error, reason domain.CredentialExclusion) application.CredentialUnavailableError {
	c.Helper()
	c.Assert(err, qt.ErrorIs, application.ErrCredentialUnavailable)
	u, ok := errors.AsType[*application.CredentialUnavailableError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(u.Reason, qt.Equals, reason)
	return *u
}

// credentialOf returns the credential of a command's entity.
func credentialOf(c *qt.C, e application.Entity) application.ManagedCredential {
	c.Helper()
	ce, ok := e.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("entity %T", e))
	return ce.Credential
}

// TestAddCredential checks that a new credential keeps its key in the
// secret store only, under a reference its control names, with an
// unknown health; that the audit record names fields and never values;
// and that a replay returns the first result and drops the key it sent.
func TestAddCredential(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	key := e.key()
	cmd := application.AddCredential{
		Workspace: e.ws, Key: key, Name: "  Team key ", Provider: domain.ProviderOpenAI, Priority: 2,
		Models: []string{"m"}, Endpoints: []string{"https://api.example.com"}, Secret: []byte(keyMaterial),
	}
	res, err := e.svc.AddCredential(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	m := credentialOf(c, res.Entity)
	c.Assert(m.Control.Name(), qt.Equals, "Team key")
	c.Assert(m.Control.State(), qt.Equals, domain.CredentialEnabled)
	c.Assert(m.Health.State(), qt.Equals, domain.HealthUnknown)
	ref := m.Control.SecretRef()
	c.Assert(strings.HasPrefix(ref, "credential/"+m.Control.ID().String()+"/"), qt.IsTrue, qt.Commentf("%s", ref))
	c.Assert(e.secrets.refs(), qt.DeepEquals, []string{ref})
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: application.KindCredential, ID: m.Control.ID().String(), Revision: 1}})

	state := e.store.snapshot()
	last := state.audits[len(state.audits)-1]
	c.Assert(last.CommandType, qt.Equals, application.CommandAddCredential)
	c.Assert(last.Affected[0].Fields, qt.DeepEquals, []string{"name", "provider", "priority", "state", "secret_ref"})
	for _, r := range state.receipts {
		c.Assert(strings.Contains(string(r.Result), keyMaterial), qt.IsFalse, qt.Commentf("a receipt never holds the key"))
	}

	again, err := e.svc.AddCredential(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(credentialOf(c, again.Entity).Control.SecretRef(), qt.Equals, ref)
	c.Assert(e.secrets.refs(), qt.DeepEquals, []string{ref}, qt.Commentf("the replay's own key is dropped"))

	status, err := e.svc.ListCredentials(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(status, qt.HasLen, 1)
	c.Assert(status[0].Eligibility.Scope(), qt.Equals, domain.CredentialGeneral)
	c.Assert(status[0].Availability, qt.Equals, domain.CredentialAvailability{Usable: true})
}

// TestAddCredentialDropsTheKeyOfAFailedCommand checks that a key whose
// command did not commit does not stay in the secret store, and that a
// secret store that refuses the key leaves no credential.
func TestAddCredentialDropsTheKeyOfAFailedCommand(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	missing, err := domain.OrganizationIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	_, err = e.add(e.actor, missing)
	assertField(c, err, "organization_id", domain.ReasonInvalidValue)
	c.Assert(e.secrets.refs(), qt.HasLen, 0)

	_, err = e.svc.AddCredential(t.Context(), e.actor, application.AddCredential{
		Workspace: e.ws, Key: e.key(), Name: "No key", Provider: domain.ProviderOpenAI,
	})
	assertField(c, err, "secret", domain.ReasonRequired)

	e.secrets.failPut = errors.New("keychain locked")
	_, err = e.add(e.actor, domain.OrganizationID{})
	c.Assert(err, qt.ErrorMatches, ".*keychain locked")
	status, err := e.svc.ListCredentials(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(status, qt.HasLen, 0)
}

// TestCredentialCommandsNeedTheAdminScope checks that an MCP client
// manages and reads credentials only with the admin scope, and that a
// refused client leaves no key behind.
func TestCredentialCommandsNeedTheAdminScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	_, tok := e.register("agent", domain.DefaultScopes)
	agent := e.login("agent", tok)
	_, err := e.add(agent, domain.OrganizationID{})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(err, qt.ErrorMatches, "the MCP client agent does not have the admin scope")
	c.Assert(e.secrets.refs(), qt.HasLen, 0)
	_, err = e.svc.ListCredentials(t.Context(), agent, e.ws)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)

	_, tok = e.register("keys", domain.ScopeAdmin)
	admin := e.login("keys", tok)
	m, err := e.add(admin, domain.OrganizationID{})
	c.Assert(err, qt.IsNil)
	res, err := e.svc.DisableCredential(t.Context(), agent, application.ChangeCredential{
		Workspace: e.ws, Key: e.key(), ID: m.Control.ID(), ExpectedRevision: m.Control.Revision(),
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("%+v", res))
	_, err = e.svc.DisableCredential(t.Context(), admin, application.ChangeCredential{
		Workspace: e.ws, Key: e.key(), ID: m.Control.ID(), ExpectedRevision: m.Control.Revision(),
	})
	c.Assert(err, qt.IsNil)
	status, err := e.svc.ListCredentials(t.Context(), admin, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(status[0].Availability.Reason, qt.Equals, domain.ExcludedDisabled)
}

// TestManualDisableIsNeverOverridden checks that a disabled credential
// stays disabled through successes and the end of every backoff, and that
// only Enable brings it back.
func TestManualDisableIsNeverOverridden(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	m = e.mustChange(e.svc.DisableCredential, m, application.ChangeCredential{})
	_, err = e.lease(m.Control.ID())
	unavailable(c, err, domain.ExcludedDisabled)

	// The attempt leased before the disable succeeds: its generation is
	// gone, so it changes nothing.
	after := e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: lease.Generation, Success: true})
	c.Assert(after.Health.State(), qt.Equals, domain.HealthUnknown)
	// Even an outcome of the current generation never enables it.
	after = e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: m.Control.Generation(), Success: true})
	c.Assert(after.Health.State(), qt.Equals, domain.HealthHealthy)
	c.Assert(after.Control.State(), qt.Equals, domain.CredentialDisabled)
	e.clock.advance(24 * time.Hour)
	_, err = e.lease(m.Control.ID())
	u := unavailable(c, err, domain.ExcludedDisabled)
	c.Assert(u.Until.IsZero(), qt.IsTrue, qt.Commentf("a manual disable has no automatic end"))

	_, _, err = e.change(e.svc.RetryCredential, m, application.ChangeCredential{})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition, qt.Commentf("retry needs an enabled credential"))
	m = e.mustChange(e.svc.EnableCredential, m, application.ChangeCredential{Retry: true})
	_, err = e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
}

// TestResumeAfterRepairedCredential checks that an invalid key needs the
// user's attention and is never retried on its own, that a replaced key
// starts again as unknown, and that Retry now clears a backoff for one
// probe while keeping the failure history.
func TestResumeAfterRepairedCredential(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	m = e.outcome(m.Control.ID(), domain.CredentialOutcome{
		Generation: lease.Generation, Failure: domain.FailureCredential, Reason: "invalid x-api-key",
	})
	c.Assert(m.Health.State(), qt.Equals, domain.HealthNeedsAttention)
	e.clock.advance(48 * time.Hour)
	_, err = e.lease(m.Control.ID())
	u := unavailable(c, err, domain.ExcludedNeedsAttention)
	c.Assert(u.Until.IsZero(), qt.IsTrue)

	old := m.Control.SecretRef()
	res, err := e.svc.ReplaceCredentialSecret(t.Context(), e.actor, application.ReplaceCredentialSecret{
		Workspace: e.ws, Key: e.key(), ID: m.Control.ID(), ExpectedRevision: m.Control.Revision(), Secret: []byte("sk-new"),
	})
	c.Assert(err, qt.IsNil)
	m = credentialOf(c, res.Entity)
	c.Assert(m.Health.State(), qt.Equals, domain.HealthUnknown)
	c.Assert(m.Control.SecretRef(), qt.Not(qt.Equals), old)
	c.Assert(e.secrets.refs(), qt.DeepEquals, []string{m.Control.SecretRef()}, qt.Commentf("the old key is deleted"))
	lease, err = e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(lease.Probe, qt.IsFalse)

	// A transient failure backs off; Retry now makes the next attempt one
	// probe at once and keeps the count.
	m = e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: lease.Generation, Failure: domain.FailureTransient})
	c.Assert(m.Health.State(), qt.Equals, domain.HealthBackoff)
	_, err = e.lease(m.Control.ID())
	unavailable(c, err, domain.ExcludedBackoff)
	m = e.mustChange(e.svc.RetryCredential, m, application.ChangeCredential{})
	c.Assert(m.Health.ConsecutiveFailures(), qt.Equals, 1)
	lease, err = e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(lease.Probe, qt.IsTrue)
	m = e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: lease.Generation, Success: true})
	c.Assert(m.Health.State(), qt.Equals, domain.HealthHealthy)
	c.Assert(m.Health.ConsecutiveFailures(), qt.Equals, 0)

	// A healthy credential has no delay to clear.
	_, res, err = e.change(e.svc.RetryCredential, m, application.ChangeCredential{})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
}

// TestPauseAndDeleteDuringInFlightWork checks that a pause or a delete
// stops new leases at once, that the outcome of an attempt leased before
// either changes nothing, that a pause ends on its own and that a delete
// drops the key and keeps the record.
func TestPauseAndDeleteDuringInFlightWork(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	inFlight, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	until := e.clock.Now().Add(time.Hour)
	m = e.mustChange(e.svc.PauseCredential, m, application.ChangeCredential{Until: until})
	_, err = e.lease(m.Control.ID())
	u := unavailable(c, err, domain.ExcludedPaused)
	c.Assert(u.Until, qt.Equals, domain.Instant(until))
	stale := e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: inFlight.Generation, Failure: domain.FailureQuota})
	c.Assert(stale.Health.State(), qt.Equals, domain.HealthUnknown, qt.Commentf("an old generation cannot change the health"))

	e.clock.advance(2 * time.Hour)
	inFlight, err = e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil, qt.Commentf("the pause ended as the user asked"))

	ref := m.Control.SecretRef()
	m = e.mustChange(e.svc.DeleteCredential, m, application.ChangeCredential{})
	c.Assert(m.Control.State(), qt.Equals, domain.CredentialDeleted)
	c.Assert(m.Control.SecretRef(), qt.Equals, "")
	c.Assert(e.secrets.refs(), qt.Not(qt.Contains), ref)
	_, err = e.lease(m.Control.ID())
	unavailable(c, err, domain.ExcludedDeleted)
	late := e.outcome(m.Control.ID(), domain.CredentialOutcome{Generation: inFlight.Generation, Success: true})
	c.Assert(late.Health.State(), qt.Equals, domain.HealthUnknown)
	status, err := e.svc.ListCredentials(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(status, qt.HasLen, 1, qt.Commentf("a deleted credential stays attributable"))
	_, _, err = e.change(e.svc.ResumeCredential, m, application.ChangeCredential{})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
}

// TestCredentialRevisionConflict checks that a change at a stale revision
// is refused with the current credential.
func TestCredentialRevisionConflict(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	e.mustChange(e.svc.DisableCredential, m, application.ChangeCredential{})
	_, _, err := e.change(e.svc.EnableCredential, m, application.ChangeCredential{})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(credentialOf(c, conflict.Current).Control.State(), qt.Equals, domain.CredentialDisabled)
}

// TestCredentialProbeIsLeasedOnce checks the half-open state: once a
// backoff ends, of many concurrent attempts exactly one gets the probe,
// and the others wait for it until its lease ends.
func TestCredentialProbeIsLeasedOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	m := e.mustAdd()
	lease, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil)
	m = e.outcome(m.Control.ID(), domain.CredentialOutcome{
		Generation: lease.Generation, Failure: domain.FailureRateLimit, RetryAfter: 30 * time.Second,
	})
	c.Assert(m.Health.Record().NextRetryAt.Sub(m.Health.Record().LastFailureAt) >= 30*time.Second, qt.IsTrue,
		qt.Commentf("the delay is at least the vendor's hint"))
	_, err = e.lease(m.Control.ID())
	unavailable(c, err, domain.ExcludedBackoff)
	e.clock.advance(domain.DefaultHealthPolicy().Network.Cap)

	const n = 16
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		probes int
		busy   int
	)
	for range n {
		wg.Go(func() {
			l, lerr := e.lease(m.Control.ID())
			mu.Lock()
			defer mu.Unlock()
			switch {
			case lerr == nil && l.Probe:
				probes++
			case errors.Is(lerr, application.ErrCredentialUnavailable):
				busy++
			}
		})
	}
	wg.Wait()
	c.Assert(probes, qt.Equals, 1)
	c.Assert(busy, qt.Equals, n-1)

	e.clock.advance(domain.DefaultHealthPolicy().ProbeLease)
	l, err := e.lease(m.Control.ID())
	c.Assert(err, qt.IsNil, qt.Commentf("an expired lease frees the probe"))
	c.Assert(l.Probe, qt.IsTrue)
}

// TestSweepCredentialSecrets checks that the sweep at the core's start
// deletes the keys no credential names (those a crashed command left
// behind) and keeps every key a credential names, a paused one's
// included; that a key it cannot delete is counted and left for the next
// start; and that it does nothing without a secret store.
func TestSweepCredentialSecrets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	ctx := t.Context()
	live := e.mustAdd()
	paused := e.mustChange(e.svc.PauseCredential, e.mustAdd(), application.ChangeCredential{Until: e.clock.Now().Add(time.Hour)})
	gone := e.mustAdd()
	e.mustChange(e.svc.DeleteCredential, gone, application.ChangeCredential{})
	named := []string{live.Control.SecretRef(), paused.Control.SecretRef()}
	slices.Sort(named)

	const crashed, stuck = "credential/a/1", "credential/b/2"
	c.Assert(e.secrets.Put(ctx, crashed, []byte("sk-crashed")), qt.IsNil)
	c.Assert(e.secrets.Put(ctx, stuck, []byte("sk-stuck")), qt.IsNil)
	e.secrets.mu.Lock()
	e.secrets.failDelete = map[string]bool{stuck: true}
	e.secrets.mu.Unlock()

	got, err := e.svc.SweepCredentialSecrets(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, application.CredentialSweep{Kept: 2, Removed: 1, Failed: 1})
	c.Assert(e.secrets.refs(), qt.DeepEquals, slices.Sorted(slices.Values(append(slices.Clone(named), stuck))))

	e.secrets.mu.Lock()
	e.secrets.failDelete = nil
	e.secrets.mu.Unlock()
	got, err = e.svc.SweepCredentialSecrets(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, application.CredentialSweep{Kept: 2, Removed: 1}, qt.Commentf("the next start retries"))
	c.Assert(e.secrets.refs(), qt.DeepEquals, named)

	e.secrets.mu.Lock()
	e.secrets.failList = errors.New("the keychain is locked")
	e.secrets.mu.Unlock()
	_, err = e.svc.SweepCredentialSecrets(ctx)
	c.Assert(err, qt.ErrorMatches, "list the credential keys: .*")
	c.Assert(e.secrets.refs(), qt.DeepEquals, named)

	plain := application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("plain"), Lineage: lineage, Tokens: e.tokens,
		Version: version, BuildID: buildID,
	})
	c.Cleanup(plain.Close)
	got, err = plain.SweepCredentialSecrets(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, application.CredentialSweep{})
}
