package application

import (
	"context"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// The attempts of the core's model dispatch (P1-14). A dispatch starts a
// run for one logical request, reserves each attempt against the run and
// the credential it uses, and settles the attempt with what the vendor
// reported. None of these runs for an actor or writes a receipt or an
// audit record: runs, reservations, budgets and health are observed
// state, and the commands that the user runs change the credentials.

// NewRun is the input of [Service.StartInferenceRun].
type NewRun struct {
	Reanalysis  string
	Purpose     domain.InferencePurpose
	MaxAttempts int
	MaxTokens   int64
	// Duration is how long the run may take.
	Duration time.Duration
}

// StartInferenceRun stores a new open run of the workspace with its
// limits ([domain.CreateInferenceRun]).
func (s *Service) StartInferenceRun(ctx context.Context, ws domain.WorkspaceID, in NewRun) (domain.InferenceRun, error) {
	id, err := newID(s.ids, domain.RunID{}, domain.RunIDFrom, "a run")
	if err != nil {
		return domain.InferenceRun{}, err
	}
	run, err := domain.CreateInferenceRun(domain.NewInferenceRun{
		ID: id, WorkspaceID: ws, Purpose: in.Purpose, MaxAttempts: in.MaxAttempts, MaxTokens: in.MaxTokens,
		Duration: in.Duration, Reanalysis: in.Reanalysis,
	}, s.now())
	if err != nil {
		return domain.InferenceRun{}, err
	}
	err = s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		return tx.InsertInferenceRun(ctx, run)
	})
	if err != nil {
		return domain.InferenceRun{}, err
	}
	return run, nil
}

// EndInferenceRun ends the run: it takes no more attempts. Its open
// reservations still settle. Ending an ended run changes nothing.
func (s *Service) EndInferenceRun(ctx context.Context, ws domain.WorkspaceID, id domain.RunID) (domain.InferenceRun, error) {
	var out domain.InferenceRun
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		run, err := tx.InferenceRun(ctx, ws, id)
		if err != nil {
			return err
		}
		out = run.End(s.now())
		if out.Revision() == run.Revision() {
			return nil
		}
		return tx.UpdateInferenceRun(ctx, out, run.Revision())
	})
	if err != nil {
		return domain.InferenceRun{}, err
	}
	return out, nil
}

// AttemptRequest is one attempt a dispatch wants to make: the run it
// belongs to, the credential of a ranked grant and the tokens it may use,
// its input and its output bound.
type AttemptRequest struct {
	// AssistanceTask binds a private checklist or CLI selection to its saved task.
	AssistanceTask domain.TaskID
	GatherSource   domain.SourceConnectionID
	GatherResource string
	Run            domain.RunID
	Credential     domain.CredentialID
	Tokens         int64
	// Check the route again at the write boundary, including during fallback.
	EligibilityRevision domain.Revision
	Notes               []keyrouting.Note
}

// Attempt is a reserved attempt: the reservation that settles it, the
// generation of the credential it runs under, whether it is the one probe
// of the credential's recovery, the credential's provider and the
// reference of its key in the secret store, which the core's dispatch
// reads for this attempt alone.
type Attempt struct {
	Reservation domain.ReservationID
	Credential  domain.CredentialID
	Generation  int64
	Probe       bool
	Provider    domain.CredentialProvider
	SecretRef   string
}

// ReserveAttempt reserves one attempt at the current time, in one write
// transaction, against the credential's state and health, the run's
// budget and the credential's budget. It refuses:
//
//   - a credential that the user's state or its health excludes, with an
//     error classified [ErrCredentialUnavailable] ([CredentialUnavailableError]);
//   - an attempt the run or the credential's budget does not cover, with an
//     error classified [domain.ErrBudgetDeferred] ([domain.BudgetDeferredError]),
//     which says whether a later time lifts it.
//
// A credential due for a probe serves it alone: its lease starts now, so
// a concurrent attempt finds the probe in flight and is refused until the
// probe ends or its lease does. The run's limits count every attempt,
// whichever credential it uses, so a retry or a fallback to another key
// or provider never resets them.
func (s *Service) ReserveAttempt(ctx context.Context, ws domain.WorkspaceID, req AttemptRequest) (Attempt, error) {
	rid, err := newID(s.ids, domain.ReservationID{}, domain.ReservationIDFrom, "a reservation")
	if err != nil {
		return Attempt{}, err
	}
	var out Attempt
	err = s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		attempt, reserveErr := s.reserveAttempt(ctx, tx, ws, req, rid)
		out = attempt
		return reserveErr
	})
	if err != nil {
		return Attempt{}, err
	}
	return out, nil
}

func (s *Service) reserveAttempt(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, req AttemptRequest, rid domain.ReservationID,
) (Attempt, error) {
	m, err := tx.ManagedCredential(ctx, ws, req.Credential)
	if err != nil {
		return Attempt{}, err
	}
	if checkErr := checkAttemptInputs(ctx, tx, ws, req); checkErr != nil {
		return Attempt{}, checkErr
	}
	run, err := tx.InferenceRun(ctx, ws, req.Run)
	if err != nil {
		return Attempt{}, err
	}
	now := s.now()
	a := domain.AvailabilityAt(m.Control, m.Health, now)
	if !a.Usable {
		return Attempt{}, errx.Classify(&CredentialUnavailableError{Reason: a.Reason, Until: a.Until}, ErrCredentialUnavailable)
	}
	nextRun, err := run.Reserve(req.Tokens, now)
	if err != nil {
		return Attempt{}, err
	}
	budget, err := m.Budget.Reserve(req.Tokens, now)
	if err != nil {
		return Attempt{}, err
	}
	if a.Probe {
		h, probeErr := m.Health.TakeProbe(now, s.healthPolicy().ProbeLease)
		if probeErr != nil {
			return Attempt{}, probeErr
		}
		if writeErr := tx.UpdateCredentialHealth(ctx, h, m.Health.Revision()); writeErr != nil {
			return Attempt{}, writeErr
		}
	}
	res := domain.NewReservation(rid, run, m.Control, a.Probe, req.Tokens, now)
	if writeErr := tx.UpdateInferenceRun(ctx, nextRun, run.Revision()); writeErr != nil {
		return Attempt{}, writeErr
	}
	if writeErr := tx.UpdateCredentialBudget(ctx, budget, m.Budget.Revision()); writeErr != nil {
		return Attempt{}, writeErr
	}
	if writeErr := tx.InsertReservation(ctx, res); writeErr != nil {
		return Attempt{}, writeErr
	}
	return Attempt{
		Reservation: rid, Credential: req.Credential, Generation: m.Control.Generation(), Probe: a.Probe,
		Provider: m.Control.Record().Provider, SecretRef: m.Control.SecretRef(),
	}, nil
}

func verifyCredentialBinding(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.CredentialID, revision domain.Revision,
) error {
	elig, err := tx.CredentialEligibilities(ctx, ws)
	if err != nil {
		return err
	}
	for i := range elig {
		candidate := &elig[i]
		if candidate.ID() == id && candidate.Revision() == revision {
			return nil
		}
	}
	return ErrAnalysisStale
}

// SettleAttempt settles a reserved attempt with the usage the vendor
// reported and applies its outcome to the credential's health, in one
// write transaction, and returns the credential as it is then. The run
// and the credential's budget are charged [domain.AttemptUsage.Charge]:
// an attempt the vendor did not report keeps its whole reservation. The
// outcome counts for the generation the attempt was reserved under, so
// an attempt that began before the user paused, disabled, deleted,
// retried or replaced the key cannot undo that; the user's state is never
// changed here. A reservation that is already settled is refused.
func (s *Service) SettleAttempt(
	ctx context.Context, ws domain.WorkspaceID, id domain.ReservationID, usage domain.AttemptUsage, o domain.CredentialOutcome,
) (ManagedCredential, error) {
	u, jerr := s.jitter()
	if jerr != nil {
		return ManagedCredential{}, jerr
	}
	var out ManagedCredential
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		res, err := tx.Reservation(ctx, ws, id)
		if err != nil {
			return err
		}
		now := s.now()
		if o.At.IsZero() {
			o.At = now
		}
		o.Generation = res.Record().Generation
		out, err = settleAttempt(ctx, tx, res, usage, now)
		if err != nil {
			return err
		}
		h, changed, err := out.Health.Apply(o, s.healthPolicy(), u)
		if err != nil {
			return err
		}
		if changed {
			if writeErr := tx.UpdateCredentialHealth(ctx, h, out.Health.Revision()); writeErr != nil {
				return writeErr
			}
			out.Health = h
		}
		return nil
	})
	if err != nil {
		return ManagedCredential{}, err
	}
	return out, nil
}

// settleAttempt settles res with usage at now and charges the run and the
// credential's budget; it returns the credential with its new budget.
func settleAttempt(
	ctx context.Context, tx Tx, res domain.Reservation, usage domain.AttemptUsage, now time.Time,
) (ManagedCredential, error) {
	r := res.Record()
	settled, err := res.Settle(usage, now)
	if err != nil {
		return ManagedCredential{}, err
	}
	charged := settled.Record().Charged
	m, err := tx.ManagedCredential(ctx, r.WorkspaceID, r.Credential)
	if err != nil {
		return ManagedCredential{}, err
	}
	run, err := tx.InferenceRun(ctx, r.WorkspaceID, r.Run)
	if err != nil {
		return ManagedCredential{}, err
	}
	budget := m.Budget.Settle(r.Tokens, charged, now)
	if writeErr := tx.SettleReservation(ctx, settled); writeErr != nil {
		return ManagedCredential{}, writeErr
	}
	if writeErr := tx.UpdateInferenceRun(ctx, run.Settle(r.Tokens, charged, now), run.Revision()); writeErr != nil {
		return ManagedCredential{}, writeErr
	}
	if writeErr := tx.UpdateCredentialBudget(ctx, budget, m.Budget.Revision()); writeErr != nil {
		return ManagedCredential{}, writeErr
	}
	m.Budget = budget
	return m, nil
}

// SettleAbandonedAttempts settles every reservation that a core left
// open when it stopped: nothing will report those attempts, so each is
// charged its whole reservation, and their credentials' health is left
// as it is (a probe's lease ends on its own). It must run before the core
// dispatches, and returns the number it settled.
func (s *Service) SettleAbandonedAttempts(ctx context.Context) (int, error) {
	n := 0
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		open, err := tx.OpenReservations(ctx)
		if err != nil {
			return err
		}
		now := s.now()
		for i := range open {
			if _, settleErr := settleAttempt(ctx, tx, open[i], domain.AttemptUsage{Accounting: domain.UsageUnavailable}, now); settleErr != nil {
				return settleErr
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func checkAttemptInputs(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, req AttemptRequest) error {
	if req.EligibilityRevision != 0 {
		if bindErr := verifyCredentialBinding(ctx, tx, ws, req.Credential, req.EligibilityRevision); bindErr != nil {
			return bindErr
		}
	}
	if !req.AssistanceTask.IsZero() {
		if err := checkGuideKey(ctx, tx, ws, req.AssistanceTask, req.Credential); err != nil {
			return err
		}
	}
	if !req.GatherSource.IsZero() {
		return recheckGatherScope(ctx, tx, ws, req.AssistanceTask, &SourceSchedule{
			Connection: req.GatherSource, Resource: req.GatherResource, Capability: domain.CapabilityModelAssisted,
		})
	}
	return verifyAnalysisNotes(ctx, tx, ws, req.Notes)
}
