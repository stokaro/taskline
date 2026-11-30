package application

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxCredentialKeyLength is the largest key a credential stores, in bytes:
// the most the secret store keeps.
const MaxCredentialKeyLength = 16 << 10

// ErrCredentialSecrets means the key could not be stored.
var ErrCredentialSecrets = errx.NewSentinel("credential secret store unavailable")

// AddCredential asks for a new managed inference credential: its
// eligibility, its control and its key. The key never enters the
// database, a receipt, an audit record or the request hash; a retry with
// the same idempotency key returns the first result whatever key it
// carries.
type AddCredential struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated credential ID; zero lets the service
	// generate one, which the receipt keeps.
	ID       domain.CredentialID
	Name     string
	Provider domain.CredentialProvider
	Priority int
	// Organization makes it an organization credential, which processes
	// that organization's notes only; zero makes it a general one.
	Organization domain.OrganizationID
	// Principal is the execution principal the credential serves; zero
	// means the actor.
	Principal domain.PrincipalID
	Models    []string
	Endpoints []string
	// Secret is the key. It is required and never kept by the command
	// layer.
	Secret []byte
}

// ReplaceCredentialSecret asks to store a new key for a credential at
// the revision the caller last saw. The health starts again as unknown.
type ReplaceCredentialSecret struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.CredentialID
	ExpectedRevision domain.Revision
	Secret           []byte
}

// ChangeCredential asks for a change of a credential's state at the
// revision the caller last saw: pause, resume, disable, enable, retry or
// delete, by the method called.
type ChangeCredential struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.CredentialID
	ExpectedRevision domain.Revision
	// Until is the end of a pause; only PauseCredential reads it.
	Until time.Time
	// Retry asks ResumeCredential and EnableCredential to request one
	// probe in the same change, as Resume and retry and Enable and retry
	// do.
	Retry bool
}

// CredentialEntity is a managed credential as a command left it.
type CredentialEntity struct {
	Credential ManagedCredential
}

func (e CredentialEntity) encode() ([]byte, error) { return encodeCredential(e.Credential) }

func (e CredentialEntity) ref() Affected {
	c := e.Credential.Control
	return Affected{Kind: KindCredential, ID: c.ID().String(), Revision: c.Revision()}
}

// CredentialStatus is what the status view shows of a credential: its
// eligibility, its control, its health and whether it can serve an
// attempt now. It never holds the key.
type CredentialStatus struct {
	Eligibility  domain.CredentialEligibility
	Credential   ManagedCredential
	Availability domain.CredentialAvailability
}

// AddCredential stores a new credential: its key in the secret store under
// a new reference, then its eligibility, its control and its unknown
// health in one transaction. A key whose transaction does not commit, and
// the key of a retry that replays the first result, is deleted again. A
// workspace holds at most [domain.MaxCredentials] managed credentials,
// deleted ones included.
func (s *Service) AddCredential(ctx context.Context, actor Actor, cmd AddCredential) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if err := checkSecret(cmd.Secret); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAddCredential, cmd.Workspace, struct {
		ID           string   `json:"id,omitzero"`
		Name         string   `json:"name"`
		Provider     string   `json:"provider"`
		Priority     int      `json:"priority"`
		Organization string   `json:"organization_id,omitzero"`
		Principal    string   `json:"principal_id,omitzero"`
		Models       []string `json:"models"`
		Endpoints    []string `json:"endpoints"`
	}{
		cmd.ID.String(), cmd.Name, string(cmd.Provider), cmd.Priority, cmd.Organization.String(), cmd.Principal.String(),
		cmd.Models, cmd.Endpoints,
	})
	if err != nil {
		return MutationResult{}, err
	}
	if err = s.checkScope(ctx, actor, domain.ScopeAdmin); err != nil {
		return MutationResult{}, s.refuse(ctx, actor, CommandAddCredential, target{}, err)
	}
	id, err := newID(s.ids, cmd.ID, domain.CredentialIDFrom, "a credential")
	if err != nil {
		return MutationResult{}, err
	}
	ref, err := s.putSecret(ctx, id, cmd.Secret)
	if err != nil {
		return MutationResult{}, err
	}
	res, err := s.mutate(ctx, actor, mutation{
		command: CommandAddCredential, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return addCredential(ctx, tx, actor, cmd, id, ref, now)
		},
	})
	if err != nil || res.Replayed {
		s.dropSecret(ctx, ref)
	}
	return res, err
}

func addCredential(
	ctx context.Context, tx Tx, actor Actor, cmd AddCredential, id domain.CredentialID, ref string, now time.Time,
) (applied, error) {
	all, err := tx.ManagedCredentials(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	if len(all) >= domain.MaxCredentials {
		return applied{}, tooMany("credentials", domain.MaxCredentials)
	}
	principal := cmd.Principal
	if principal.IsZero() {
		principal = actor.Principal
	}
	scope := domain.CredentialGeneral
	if !cmd.Organization.IsZero() {
		scope = domain.CredentialOrganization
		if _, err = tx.Organization(ctx, cmd.Workspace, cmd.Organization); err != nil {
			if errors.Is(err, ErrNotFound) {
				return applied{}, domain.Invalid("organization_id", domain.ReasonInvalidValue, "the organization does not exist")
			}
			return applied{}, err
		}
	}
	if member, merr := tx.IsMember(ctx, cmd.Workspace, principal); merr != nil || !member {
		if merr != nil {
			return applied{}, merr
		}
		return applied{}, domain.Invalid("principal_id", domain.ReasonInvalidValue, "the execution principal is not a member of the workspace")
	}
	elig, err := domain.CreateCredentialEligibility(domain.NewCredentialEligibility{
		ID: id, WorkspaceID: cmd.Workspace, Scope: scope, Organization: cmd.Organization, Principal: principal,
		Models: cmd.Models, Endpoints: cmd.Endpoints, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	ctl, err := domain.CreateCredentialControl(domain.NewCredentialControl{
		ID: id, WorkspaceID: cmd.Workspace, Name: cmd.Name, Provider: cmd.Provider, Priority: cmd.Priority, SecretRef: ref,
		At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	if err := tx.InsertCredentialEligibility(ctx, elig); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the credential ID is already in use")
		}
		return applied{}, err
	}
	m := ManagedCredential{
		Control: ctl, Health: domain.NewCredentialHealth(ctl, now), Budget: domain.NewCredentialBudget(cmd.Workspace, id, now),
	}
	if err := tx.InsertManagedCredential(ctx, m); err != nil {
		return applied{}, err
	}
	return applied{
		entity:  CredentialEntity{Credential: m},
		touched: []AuditEntry{touchCredential(domain.CredentialControl{}, ctl)},
	}, nil
}

// ReplaceCredentialSecret stores a new key for a credential under a new
// reference, then points the control at it, advancing its generation, and
// starts its health again as unknown. Once that commits the old key is
// deleted; a key whose change did not commit is deleted instead. An
// outcome of an attempt made with the old key no longer changes the
// health.
func (s *Service) ReplaceCredentialSecret(ctx context.Context, actor Actor, cmd ReplaceCredentialSecret) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "credential", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	if err := checkSecret(cmd.Secret); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandReplaceCredentialSecret, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision)})
	if err != nil {
		return MutationResult{}, err
	}
	if err = s.checkScope(ctx, actor, domain.ScopeAdmin); err != nil {
		return MutationResult{}, s.refuse(ctx, actor, CommandReplaceCredentialSecret, credentialTarget(cmd.ID), err)
	}
	ref, err := s.putSecret(ctx, cmd.ID, cmd.Secret)
	if err != nil {
		return MutationResult{}, err
	}
	var old string
	res, err := s.mutate(ctx, actor, mutation{
		command: CommandReplaceCredentialSecret, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		target: credentialTarget(cmd.ID), scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return changeCredential(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision,
				func(m ManagedCredential) (ManagedCredential, error) {
					old = m.Control.SecretRef()
					c, rerr := m.Control.ReplaceSecret(ref, now, actor.Principal)
					if rerr != nil {
						return ManagedCredential{}, rerr
					}
					return ManagedCredential{Control: c, Health: m.Health.Reset(c, now), Budget: m.Budget}, nil
				})
		},
	})
	if err != nil || res.Replayed {
		s.dropSecret(ctx, ref)
		return res, err
	}
	s.dropSecret(ctx, old)
	return res, nil
}

// PauseCredential pauses an enabled or paused credential until
// cmd.Until. New dispatch stops at once; the credential is enabled again
// at the end of the pause.
func (s *Service) PauseCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	return s.changeCredential(ctx, actor, CommandPauseCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		c, err := m.Control.Pause(cmd.Until, now, actor.Principal)
		return rebound(m, c, err, now)
	})
}

// ResumeCredential ends a pause. With cmd.Retry it also clears the
// automatic delay and requests one probe, in the same change.
func (s *Service) ResumeCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	return s.changeCredential(ctx, actor, CommandResumeCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		c, err := m.Control.Resume(now, actor.Principal)
		return cmd.retryIfAsked(rebound(m, c, err, now))
	})
}

// DisableCredential disables an enabled or paused credential with no end.
// Nothing automatic enables it again.
func (s *Service) DisableCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	return s.changeCredential(ctx, actor, CommandDisableCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		c, err := m.Control.Disable(now, actor.Principal)
		return rebound(m, c, err, now)
	})
}

// EnableCredential enables a disabled credential. With cmd.Retry it also
// clears the automatic delay and requests one probe, in the same change.
func (s *Service) EnableCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	return s.changeCredential(ctx, actor, CommandEnableCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		c, err := m.Control.Enable(now, actor.Principal)
		return cmd.retryIfAsked(rebound(m, c, err, now))
	})
}

// RetryCredential clears the automatic delay of an enabled credential and
// requests one probe, keeping its failure history. It advances the
// generation, so an attempt reserved before it cannot undo it. A
// credential with no delay to clear, unknown or healthy, or whose probe
// holds a live lease, is left as it is ([OutcomeUnchanged]).
func (s *Service) RetryCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	return s.changeCredential(ctx, actor, CommandRetryCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		c, err := m.Control.Retry(now, actor.Principal)
		if err != nil {
			return ManagedCredential{}, err
		}
		if _, due := m.Health.RetryNow(now); !due {
			return m, nil
		}
		next, err := rebound(m, c, nil, now)
		return retried(next, now), err
	})
}

// DeleteCredential deletes a credential: its control loses its key's
// reference, so no dispatch can read the key from then on, and the key is
// deleted from the secret store once the change commits. The control, the
// eligibility and the audit records stay, so earlier attempts stay
// attributable.
func (s *Service) DeleteCredential(ctx context.Context, actor Actor, cmd ChangeCredential) (MutationResult, error) {
	var old string
	res, err := s.changeCredential(ctx, actor, CommandDeleteCredential, cmd, func(
		m ManagedCredential, now time.Time,
	) (ManagedCredential, error) {
		old = m.Control.SecretRef()
		c, err := m.Control.Delete(now, actor.Principal)
		return rebound(m, c, err, now)
	})
	if err == nil && !res.Replayed {
		s.dropSecret(ctx, old)
	}
	return res, err
}

// SetCredentialBudget is the input of [Service.SetCredentialBudget].
type SetCredentialBudget struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.CredentialID
	ExpectedRevision domain.Revision
	// Window and WindowTokens bound the tokens of the provider account
	// per window, and MaxInFlight the attempts at once; zero tokens or
	// zero in flight is no limit.
	Window       time.Duration
	WindowTokens int64
	MaxInFlight  int
}

// SetCredentialBudget sets the limits of a credential's budget
// ([domain.CredentialBudget.SetLimits]). The current window keeps its use,
// so lowering a limit takes effect at once and raising one does not
// forget what was spent. The control moves to its next revision and keeps
// its generation, so the attempts in flight keep their outcome.
func (s *Service) SetCredentialBudget(ctx context.Context, actor Actor, cmd SetCredentialBudget) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "credential", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSetCredentialBudget, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
		Window           int64  `json:"window_seconds"`
		WindowTokens     int64  `json:"window_tokens"`
		MaxInFlight      int    `json:"max_in_flight"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), int64(cmd.Window / time.Second), cmd.WindowTokens, cmd.MaxInFlight})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSetCredentialBudget, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		target: credentialTarget(cmd.ID), scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			a, err := changeCredential(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision,
				func(m ManagedCredential) (ManagedCredential, error) {
					c, err := m.Control.Edited(now, actor.Principal)
					if err != nil {
						return ManagedCredential{}, err
					}
					b, err := m.Budget.SetLimits(cmd.Window, cmd.WindowTokens, cmd.MaxInFlight, now)
					if err != nil {
						return ManagedCredential{}, err
					}
					return ManagedCredential{Control: c, Health: m.Health, Budget: b}, nil
				})
			if err != nil {
				return applied{}, err
			}
			a.touched[0].Fields = append(a.touched[0].Fields, "budget")
			return a, nil
		},
	})
}

// changeCredential runs a change of a credential's state at the expected
// revision.
func (s *Service) changeCredential(
	ctx context.Context, actor Actor, command string, cmd ChangeCredential,
	change func(m ManagedCredential, now time.Time) (ManagedCredential, error),
) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "credential", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(command, cmd.Workspace, struct {
		ID               string    `json:"id"`
		ExpectedRevision int64     `json:"expected_revision"`
		Until            time.Time `json:"until,omitzero"`
		Retry            bool      `json:"retry,omitzero"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision), cmd.Until, cmd.Retry})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: command, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: credentialTarget(cmd.ID),
		scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return changeCredential(ctx, tx, cmd.Workspace, cmd.ID, cmd.ExpectedRevision,
				func(m ManagedCredential) (ManagedCredential, error) { return change(m, now) })
		},
	})
}

// changeCredential reads the credential, checks the expected revision,
// applies the change and stores what changed.
func changeCredential(
	ctx context.Context, tx Tx, ws domain.WorkspaceID, id domain.CredentialID, expected domain.Revision,
	change func(ManagedCredential) (ManagedCredential, error),
) (applied, error) {
	m, err := tx.ManagedCredential(ctx, ws, id)
	if err != nil {
		return applied{}, err
	}
	if m.Control.Revision() != expected {
		return applied{}, revisionConflict(expected, CredentialEntity{Credential: m})
	}
	next, err := change(m)
	if err != nil {
		return applied{}, err
	}
	if next.Control.Revision() != m.Control.Revision() {
		if err := tx.UpdateCredentialControl(ctx, next.Control, m.Control.Revision()); err != nil {
			return applied{}, err
		}
	}
	if next.Health.Revision() != m.Health.Revision() {
		if err := tx.UpdateCredentialHealth(ctx, next.Health, m.Health.Revision()); err != nil {
			return applied{}, err
		}
	}
	if next.Budget.Revision() != m.Budget.Revision() {
		if err := tx.UpdateCredentialBudget(ctx, next.Budget, m.Budget.Revision()); err != nil {
			return applied{}, err
		}
	}
	return applied{
		entity:  CredentialEntity{Credential: next},
		touched: []AuditEntry{touchCredential(m.Control, next.Control)},
	}, nil
}

// rebound returns the credential with the control c, after err of the
// change that made it, and the health bound to c's generation.
func rebound(m ManagedCredential, c domain.CredentialControl, err error, now time.Time) (ManagedCredential, error) {
	if err != nil {
		return ManagedCredential{}, err
	}
	return ManagedCredential{Control: c, Health: m.Health.Rebind(c, now), Budget: m.Budget}, nil
}

// retried returns the credential with its automatic delay cleared and one
// probe requested ([domain.CredentialHealth.RetryNow]).
func retried(m ManagedCredential, now time.Time) ManagedCredential {
	m.Health, _ = m.Health.RetryNow(now)
	return m
}

// retryIfAsked applies cmd.Retry to the outcome of a change: the
// credential m is retried at its health's update time when the change
// succeeded and the user asked for a retry in it.
func (cmd ChangeCredential) retryIfAsked(m ManagedCredential, err error) (ManagedCredential, error) {
	if err != nil || !cmd.Retry {
		return m, err
	}
	return retried(m, m.Health.Record().UpdatedAt), nil
}

// ListCredentials returns the status of every managed credential of the
// workspace, deleted ones included, by ID. Only the owner, or an MCP
// client with the admin scope, reads it. It never holds a key.
func (s *Service) ListCredentials(ctx context.Context, actor Actor, ws domain.WorkspaceID) ([]CredentialStatus, error) {
	if ws.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out []CredentialStatus
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		var err error
		out, err = s.credentialStatuses(ctx, tx, ws)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CredentialStandings returns the status of every managed credential of
// the workspace, deleted ones included, by ID, for the core's dispatch,
// which decides and ranks the grants of an attempt from it. It runs for
// no actor and never holds a key.
func (s *Service) CredentialStandings(ctx context.Context, ws domain.WorkspaceID) ([]CredentialStatus, error) {
	var out []CredentialStatus
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		var err error
		out, err = s.credentialStatuses(ctx, tx, ws)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// credentialStatuses reads the status of every managed credential of ws.
func (s *Service) credentialStatuses(ctx context.Context, tx ReadTx, ws domain.WorkspaceID) ([]CredentialStatus, error) {
	var out []CredentialStatus
	err := func() error {
		eligs, err := tx.CredentialEligibilities(ctx, ws)
		if err != nil {
			return err
		}
		byID := make(map[domain.CredentialID]domain.CredentialEligibility, len(eligs))
		for i := range eligs {
			byID[eligs[i].ID()] = eligs[i]
		}
		all, err := tx.ManagedCredentials(ctx, ws)
		if err != nil {
			return err
		}
		now := s.now()
		for i := range all {
			m := &all[i]
			e, ok := byID[m.Control.ID()]
			if !ok {
				return errx.ClassifyNew("the credential "+m.Control.ID().String()+" has no eligibility", domain.ErrCorruptRecord)
			}
			out = append(out, CredentialStatus{
				Eligibility: e, Credential: *m, Availability: domain.AvailabilityAt(m.Control, m.Health, now),
			})
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// touchCredential describes what a command did to a credential's
// control; before is the zero control for one the command created.
func touchCredential(before, after domain.CredentialControl) AuditEntry {
	return AuditEntry{
		Kind: KindCredential, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// checkSecret refuses an empty key or one above [MaxCredentialKeyLength].
func checkSecret(b []byte) error {
	switch {
	case len(b) == 0:
		return domain.Invalid("secret", domain.ReasonRequired, "the key is missing")
	case len(b) > MaxCredentialKeyLength:
		return domain.Invalid("secret", domain.ReasonTooLong,
			"the key holds "+strconv.Itoa(len(b))+" bytes; the limit is "+strconv.Itoa(MaxCredentialKeyLength))
	}
	return nil
}

// putSecret stores the key under a new reference of the credential,
// credential/<id>/<random>, and returns the reference. A new key always
// gets a new reference, so the old one stays readable until the change
// that replaces it commits.
func (s *Service) putSecret(ctx context.Context, id domain.CredentialID, key []byte) (string, error) {
	if s.secrets == nil {
		return "", errx.ClassifyNew("credential keys need a secret store", ErrCredentialSecrets)
	}
	u, err := s.ids.NewUUID()
	if err != nil {
		return "", errx.Wrap("generate a secret reference", err)
	}
	ref := "credential/" + id.String() + "/" + u.String()
	if err := s.secrets.Put(ctx, ref, key); err != nil {
		return "", errx.Wrap("store the credential key", err, ErrCredentialSecrets)
	}
	return ref, nil
}

// dropSecret deletes the key under ref, which no stored control names, if
// any. The control no longer names it, so no dispatch can read it; a
// failure leaves an unreachable key behind, which is logged by reference.
func (s *Service) dropSecret(ctx context.Context, ref string) {
	if ref == "" || s.secrets == nil {
		return
	}
	if err := s.secrets.Delete(context.WithoutCancel(ctx), ref); err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "delete an unreferenced credential key",
			slog.String("ref", ref), slog.String("error", err.Error()))
	}
}
