package sqlite_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// keyStore is a CredentialSecrets in memory.
type keyStore struct {
	mu     sync.Mutex
	values map[string]string
}

func (k *keyStore) Put(_ context.Context, ref string, key []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.values == nil {
		k.values = map[string]string{}
	}
	k.values[ref] = string(key)
	return nil
}

func (k *keyStore) Delete(_ context.Context, ref string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.values, ref)
	return nil
}

func (k *keyStore) List(context.Context) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Sorted(maps.Keys(k.values)), nil
}

// TestManagedCredentials runs the credential commands over the store: a
// credential round-trips with its control and health, a stale revision
// is a conflict, an outcome and a probe lease are stored, and the store
// reopens with them.
func TestManagedCredentials(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	keys := &keyStore{}
	svc := application.New(application.Config{
		Store: e.s, Clock: e.f.clock, IDs: e.f.ids, Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: keys,
	})
	c.Cleanup(svc.Close)
	ctx := bounded(c)

	res, err := svc.AddCredential(ctx, e.owner, application.AddCredential{
		Workspace: e.ws, Key: e.f.key(), Name: "Acme key", Provider: domain.ProviderAnthropic, Priority: 3,
		Organization: e.acme, Models: []string{"m"}, Endpoints: []string{"https://api.example.test"}, Secret: []byte("sk-acme"),
	})
	c.Assert(err, qt.IsNil)
	entity, ok := res.Entity.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue)
	m := entity.Credential
	id := m.Control.ID()

	// The sweep reads the references every control names from the store,
	// and deletes the key of a command that crashed before its commit.
	c.Assert(keys.Put(ctx, "credential/crashed/1", []byte("sk-orphan")), qt.IsNil)
	swept, err := svc.SweepCredentialSecrets(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(swept, qt.Equals, application.CredentialSweep{Kept: 1, Removed: 1})
	c.Assert(slices.Sorted(maps.Keys(keys.values)), qt.DeepEquals, []string{m.Control.SecretRef()})

	var stored application.ManagedCredential
	err = e.s.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		stored, err = tx.ManagedCredential(ctx, e.ws, id)
		return err
	})
	c.Assert(err, qt.IsNil)
	c.Assert(stored.Control.Record(), qt.Equals, m.Control.Record())
	c.Assert(stored.Health.Record(), qt.Equals, m.Health.Record())
	c.Assert(stored.Budget.Record(), qt.Equals, m.Budget.Record())

	// A budget, a run and its attempts round-trip; an attempt the vendor
	// did not report keeps its reservation, and one a stopped core left
	// open is settled the same way.
	res, err = svc.SetCredentialBudget(ctx, e.owner, application.SetCredentialBudget{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: m.Control.Revision(),
		Window: time.Hour, WindowTokens: 10000, MaxInFlight: 2,
	})
	c.Assert(err, qt.IsNil)
	entity, ok = res.Entity.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(entity.Credential.Budget.Record().WindowTokens, qt.Equals, int64(10000))
	run, err := svc.StartInferenceRun(ctx, e.ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, MaxAttempts: 3, MaxTokens: 5000, Duration: time.Hour,
	})
	c.Assert(err, qt.IsNil)
	first, err := svc.ReserveAttempt(ctx, e.ws, application.AttemptRequest{Run: run.ID(), Credential: id, Tokens: 1000})
	c.Assert(err, qt.IsNil)
	m, err = svc.SettleAttempt(ctx, e.ws, first.Reservation, domain.AttemptUsage{Accounting: domain.UsageUnavailable},
		domain.CredentialOutcome{Failure: domain.FailureRateLimit, RetryAfter: time.Minute, Reason: "rate limited\nretry"})
	c.Assert(err, qt.IsNil)
	c.Assert(m.Health.Record().LastFailureReason, qt.Equals, "rate limited retry")
	c.Assert(m.Budget.Record().Spent, qt.Equals, int64(1000))
	_, err = svc.SettleAttempt(ctx, e.ws, first.Reservation, domain.AttemptUsage{Accounting: domain.UsageMeasured},
		domain.CredentialOutcome{Success: true})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an attempt settles once"))
	err = e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		settled, rerr := tx.Reservation(ctx, e.ws, first.Reservation)
		c.Check(rerr, qt.IsNil)
		return tx.SettleReservation(ctx, settled)
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("nor does the store settle it again"))
	e.f.clock.advance(2 * time.Minute)
	open, err := svc.ReserveAttempt(ctx, e.ws, application.AttemptRequest{Run: run.ID(), Credential: id, Tokens: 500})
	c.Assert(err, qt.IsNil)
	c.Assert(open.Probe, qt.IsTrue, qt.Commentf("the backoff ended, so the attempt probes"))

	until := e.f.clock.Now().Add(time.Hour)
	_, err = svc.PauseCredential(ctx, e.owner, application.ChangeCredential{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: m.Control.Revision(), Until: until,
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.PauseCredential(ctx, e.owner, application.ChangeCredential{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: m.Control.Revision(), Until: until,
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	status, err := svc.ListCredentials(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(status, qt.HasLen, 1)
	c.Assert(status[0].Eligibility.Organization(), qt.Equals, e.acme)
	c.Assert(status[0].Credential.Control.State(), qt.Equals, domain.CredentialPaused)
	c.Assert(status[0].Credential.Health.State(), qt.Equals, domain.HealthBackoff)
	c.Assert(status[0].Availability.Reason, qt.Equals, domain.ExcludedPaused)

	ref := status[0].Credential.Control.SecretRef()
	_, err = svc.DeleteCredential(ctx, e.owner, application.ChangeCredential{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: status[0].Credential.Control.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(keys.values, qt.Not(qt.Contains), ref)

	// The store reads every managed credential when it opens.
	c.Assert(e.s.Close(), qt.IsNil)
	again := e.f.openAgain()
	c.Cleanup(func() { c.Check(again.Close(), qt.IsNil) })
	err = again.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		all, lerr := tx.ManagedCredentials(ctx, e.ws)
		c.Check(all, qt.HasLen, 1)
		if len(all) == 1 {
			c.Check(all[0].Control.State(), qt.Equals, domain.CredentialDeleted)
		}
		return lerr
	})
	c.Assert(err, qt.IsNil)

	// The attempt left open settles at the next start, at its whole
	// reservation.
	next := application.New(application.Config{
		Store: again, Clock: e.f.clock, IDs: e.f.ids, Lineage: again.Info().AuthorityLineage, Zones: tz.Database{},
	})
	c.Cleanup(next.Close)
	n, err := next.SettleAbandonedAttempts(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	n, err = next.SettleAbandonedAttempts(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)
	err = again.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		m, merr := tx.ManagedCredential(ctx, e.ws, id)
		c.Check(m.Budget.Record().Spent, qt.Equals, int64(1500))
		c.Check(m.Budget.Record().InFlight, qt.Equals, 0)
		r, rerr := tx.InferenceRun(ctx, e.ws, run.ID())
		c.Check(r.Record().Spent, qt.Equals, int64(1500))
		c.Check(r.Record().Reserved, qt.Equals, int64(0))
		s, serr := tx.Reservation(ctx, e.ws, open.Reservation)
		c.Check(s.Record().Accounting, qt.Equals, domain.UsageUnavailable)
		return errors.Join(merr, rerr, serr)
	})
	c.Assert(err, qt.IsNil)
}

// TestManagedCredentialConstraints checks the store's own refusals: a
// control without an eligibility, a second control and a secret
// reference in use.
func TestManagedCredentialConstraints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(c)
	at := e.f.clock.Now()
	elig := e.credential(c, domain.OrganizationID{}, e.owner.Principal)
	control := func(id domain.CredentialID, ref string) application.ManagedCredential {
		ctl, err := domain.CreateCredentialControl(domain.NewCredentialControl{
			ID: id, WorkspaceID: e.ws, Name: "k", Provider: domain.ProviderOpenAI, SecretRef: ref, At: at, By: e.owner.Principal,
		})
		c.Assert(err, qt.IsNil)
		return application.ManagedCredential{
			Control: ctl, Health: domain.NewCredentialHealth(ctl, at), Budget: domain.NewCredentialBudget(e.ws, id, at),
		}
	}
	insert := func(m application.ManagedCredential) error {
		return e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error { return tx.InsertManagedCredential(ctx, m) })
	}
	c.Assert(insert(control(elig.ID(), "credential/a")), qt.IsNotNil, qt.Commentf("no eligibility yet"))
	err := e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error { return tx.InsertCredentialEligibility(ctx, elig) })
	c.Assert(err, qt.IsNil)
	c.Assert(insert(control(elig.ID(), "credential/a")), qt.IsNil)
	c.Assert(insert(control(elig.ID(), "credential/b")), qt.ErrorIs, application.ErrDuplicate)

	other := e.credential(c, domain.OrganizationID{}, e.owner.Principal)
	err = e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error { return tx.InsertCredentialEligibility(ctx, other) })
	c.Assert(err, qt.IsNil)
	c.Assert(insert(control(other.ID(), "credential/a")), qt.ErrorIs, application.ErrDuplicate, qt.Commentf("a reference in use"))
}
