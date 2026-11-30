package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// CredentialProvider is the API an inference credential's key is for.
type CredentialProvider string

// Credential providers.
const (
	// ProviderAnthropic is the Claude Messages API.
	ProviderAnthropic CredentialProvider = "anthropic"
	// ProviderOpenAI is the OpenAI Chat Completions API, which other
	// vendors and local servers also offer.
	ProviderOpenAI CredentialProvider = "openai"
)

// CredentialProviders returns every provider.
func CredentialProviders() []CredentialProvider {
	return []CredentialProvider{ProviderAnthropic, ProviderOpenAI}
}

// Valid reports whether p is one of the defined providers.
func (p CredentialProvider) Valid() bool { return slices.Contains(CredentialProviders(), p) }

// CredentialState is the state the user set for a credential
// (docs/ai-and-flows.md §3). It is independent of the credential's
// health, which only attempts change ([CredentialHealth]).
type CredentialState string

// Credential states.
const (
	CredentialEnabled CredentialState = "enabled"
	// CredentialPaused is enabled again at the end of the pause.
	CredentialPaused   CredentialState = "paused"
	CredentialDisabled CredentialState = "disabled"
	// CredentialDeleted has no secret and is never used again; its
	// record stays for the attempts and audit records that name it.
	CredentialDeleted CredentialState = "deleted"
)

// CredentialStates returns every credential state.
func CredentialStates() []CredentialState {
	return []CredentialState{CredentialEnabled, CredentialPaused, CredentialDisabled, CredentialDeleted}
}

// Valid reports whether s is one of the defined states.
func (s CredentialState) Valid() bool { return slices.Contains(CredentialStates(), s) }

// Limits of a credential control. The name's length is in code points,
// the secret reference's in bytes. A workspace holds at most
// [MaxCredentials] managed credentials, deleted ones included, so the
// status of all of them is one answer of the local protocol.
const (
	MaxCredentials          = 100
	MaxCredentialNameLength = 100
	MaxCredentialPriority   = 999
	MaxSecretRefLength      = 128
)

// CredentialControlRecord is the full state of a credential control as
// plain fields.
type CredentialControlRecord struct {
	ID          CredentialID
	WorkspaceID WorkspaceID
	// Revision counts every change the user made.
	Revision Revision
	// Generation counts the changes of state and secret. A reservation
	// binds the generation it was made under, so the outcome of an
	// attempt made before a change cannot change the health the change
	// left ([CredentialHealth.Apply]).
	Generation int64
	Name       string
	Provider   CredentialProvider
	// Priority orders usable credentials: lower first.
	Priority int
	State    CredentialState
	// PausedUntil is the end of a pause, and zero in any other state.
	PausedUntil time.Time
	// SecretRef names the key in the secret store, and is empty once the
	// credential is deleted.
	SecretRef string
	CreatedAt time.Time
	CreatedBy PrincipalID
	UpdatedAt time.Time
	UpdatedBy PrincipalID
}

// CredentialControl is what the user manages of an inference credential
// (docs/data-model.md §8): its name, provider, routing priority, desired
// state and the reference of its key in the secret store. Which requests
// the credential may serve is its eligibility ([CredentialEligibility]),
// which has the same ID. It is a value.
type CredentialControl struct{ r CredentialControlRecord }

// NewCredentialControl is the input of [CreateCredentialControl].
type NewCredentialControl struct {
	ID          CredentialID
	WorkspaceID WorkspaceID
	Name        string
	Provider    CredentialProvider
	Priority    int
	SecretRef   string
	At          time.Time
	By          PrincipalID
}

// CreateCredentialControl returns a new enabled credential control at
// revision and generation 1, with its name trimmed ([NormalizeLine]).
func CreateCredentialControl(in NewCredentialControl) (CredentialControl, error) {
	if err := requireNew(in.ID, "credential", in.WorkspaceID, in.By); err != nil {
		return CredentialControl{}, err
	}
	name, err := NormalizeLine(in.Name, "name", MaxCredentialNameLength)
	if err != nil {
		return CredentialControl{}, err
	}
	if err := checkSecretRef(in.SecretRef); err != nil {
		return CredentialControl{}, err
	}
	at := Instant(in.At)
	r := CredentialControlRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Generation: 1, Name: name, Provider: in.Provider,
		Priority: in.Priority, State: CredentialEnabled, SecretRef: in.SecretRef,
		CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}
	if err := checkControl(r); err != nil {
		return CredentialControl{}, err
	}
	return CredentialControl{r: r}, nil
}

// RestoreCredentialControl rebuilds a stored credential control and
// checks it. The name is checked as stored text ([checkStoredLine]).
func RestoreCredentialControl(r CredentialControlRecord) (CredentialControl, error) {
	corrupt := func(err error) error {
		return errx.ClassifyNew("restore credential control "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return CredentialControl{}, corrupt(err)
	}
	if err := requireNew(r.ID, "credential", r.WorkspaceID, r.CreatedBy); err != nil {
		return CredentialControl{}, corrupt(err)
	}
	if err := checkStoredLine("name", r.Name, MaxCredentialNameLength); err != nil {
		return CredentialControl{}, corrupt(err)
	}
	if err := checkControl(r); err != nil {
		return CredentialControl{}, corrupt(err)
	}
	if r.Generation < 1 {
		return CredentialControl{}, corrupt(errors.New("the generation " + strconv.FormatInt(r.Generation, 10) + " is below 1"))
	}
	r.CreatedAt, r.UpdatedAt, r.PausedUntil = Instant(r.CreatedAt), Instant(r.UpdatedAt), instantOrZero(r.PausedUntil)
	return CredentialControl{r: r}, nil
}

// checkControl checks the provider, the priority, the state with its
// pause end and the secret reference against each other.
func checkControl(r CredentialControlRecord) error {
	if !r.Provider.Valid() {
		return Invalid("provider", ReasonInvalidValue, "unknown credential provider "+strconv.Quote(string(r.Provider)))
	}
	if r.Priority < 0 || r.Priority > MaxCredentialPriority {
		return Invalid("priority", ReasonInvalidValue, "the priority must be 0 to "+strconv.Itoa(MaxCredentialPriority))
	}
	if !r.State.Valid() {
		return Invalid("state", ReasonInvalidValue, "unknown credential state "+strconv.Quote(string(r.State)))
	}
	if (r.State == CredentialPaused) == r.PausedUntil.IsZero() {
		return Invalid("paused_until", ReasonInvalidValue, "a pause end goes with the paused state only")
	}
	if r.State == CredentialDeleted {
		if r.SecretRef != "" {
			return Invalid("secret_ref", ReasonInvalidValue, "a deleted credential keeps no secret reference")
		}
		return nil
	}
	return checkSecretRef(r.SecretRef)
}

// checkSecretRef checks a reference in the secret store: 1 to
// [MaxSecretRefLength] bytes of ASCII letters, digits, '/', '.', '_' and
// '-', the form the secret store accepts.
func checkSecretRef(ref string) error {
	if ref == "" {
		return Invalid("secret_ref", ReasonRequired, "the secret reference is missing")
	}
	if len(ref) > MaxSecretRefLength {
		return tooLong("secret_ref", MaxSecretRefLength, len(ref))
	}
	for i := range len(ref) {
		if !refByte(ref[i]) {
			return Invalid("secret_ref", ReasonInvalidText, "the secret reference holds a byte other than "+
				"ASCII letters, digits, '/', '.', '_' and '-'")
		}
	}
	return nil
}

func refByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '/' || b == '.' || b == '_' || b == '-'
}

func instantOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return Instant(t)
}

// Record returns the control's state as plain fields.
func (c CredentialControl) Record() CredentialControlRecord { return c.r }

// ID returns the credential's ID.
func (c CredentialControl) ID() CredentialID { return c.r.ID }

// WorkspaceID returns the workspace the credential belongs to.
func (c CredentialControl) WorkspaceID() WorkspaceID { return c.r.WorkspaceID }

// Revision returns the control's revision.
func (c CredentialControl) Revision() Revision { return c.r.Revision }

// Generation returns the control's generation.
func (c CredentialControl) Generation() int64 { return c.r.Generation }

// Name returns the credential's display name.
func (c CredentialControl) Name() string { return c.r.Name }

// State returns the stored state. A pause that ended is still paused here;
// [CredentialControl.StateAt] says what is in effect.
func (c CredentialControl) State() CredentialState { return c.r.State }

// PausedUntil returns the end of a pause, or the zero time.
func (c CredentialControl) PausedUntil() time.Time { return c.r.PausedUntil }

// Provider returns the API the key is for.
func (c CredentialControl) Provider() CredentialProvider { return c.r.Provider }

// Priority returns the routing priority: lower first.
func (c CredentialControl) Priority() int { return c.r.Priority }

// SecretRef returns the reference of the key in the secret store, or ""
// for a deleted credential.
func (c CredentialControl) SecretRef() string { return c.r.SecretRef }

// StateAt returns the state in effect at now: a pause that ended by now
// is enabled again, as the user asked when setting it, though the stored
// state stays paused until a command changes it.
func (c CredentialControl) StateAt(now time.Time) CredentialState {
	if c.r.State == CredentialPaused && !now.Before(c.r.PausedUntil) {
		return CredentialEnabled
	}
	return c.r.State
}

// Pause returns the control paused until until, which must be after at.
// A paused credential is paused again with the new end; a disabled or
// deleted one cannot be paused.
func (c CredentialControl) Pause(until, at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State == CredentialDisabled || c.r.State == CredentialDeleted {
		return CredentialControl{}, c.transition("pause")
	}
	until = Instant(until)
	if !until.After(Instant(at)) {
		return CredentialControl{}, Invalid("until", ReasonInvalidValue, "the end of a pause must be in the future")
	}
	next := c.changed(at, by)
	next.r.State, next.r.PausedUntil = CredentialPaused, until
	return next, nil
}

// Resume returns a paused control enabled. A pause that has ended counts
// as paused still, so the stored state catches up.
func (c CredentialControl) Resume(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State != CredentialPaused {
		return CredentialControl{}, c.transition("resume")
	}
	next := c.changed(at, by)
	next.r.State, next.r.PausedUntil = CredentialEnabled, time.Time{}
	return next, nil
}

// Disable returns an enabled or paused control disabled, with no end and
// no automatic return.
func (c CredentialControl) Disable(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State == CredentialDisabled || c.r.State == CredentialDeleted {
		return CredentialControl{}, c.transition("disable")
	}
	next := c.changed(at, by)
	next.r.State, next.r.PausedUntil = CredentialDisabled, time.Time{}
	return next, nil
}

// Enable returns a disabled control enabled.
func (c CredentialControl) Enable(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State != CredentialDisabled {
		return CredentialControl{}, c.transition("enable")
	}
	next := c.changed(at, by)
	next.r.State = CredentialEnabled
	return next, nil
}

// Retry returns the control at its next generation, as the user's request
// for one probe now ([CredentialHealth.RetryNow]). Only a credential
// that is enabled at that instant may be retried; a pause that ended counts as enabled, and
// its stored state catches up.
func (c CredentialControl) Retry(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.StateAt(Instant(at)) != CredentialEnabled {
		return CredentialControl{}, c.transition("retry")
	}
	next := c.changed(at, by)
	next.r.State, next.r.PausedUntil = CredentialEnabled, time.Time{}
	return next, nil
}

// Delete returns the control deleted, without its secret reference. The
// caller deletes the secret the reference named ([CredentialControl.SecretRef]
// of c) once the change is durable.
func (c CredentialControl) Delete(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State == CredentialDeleted {
		return CredentialControl{}, c.transition("delete")
	}
	next := c.changed(at, by)
	next.r.State, next.r.PausedUntil, next.r.SecretRef = CredentialDeleted, time.Time{}, ""
	return next, nil
}

// ReplaceSecret returns the control with a new secret reference and its
// state kept. The caller deletes the old secret once the change is
// durable.
func (c CredentialControl) ReplaceSecret(ref string, at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State == CredentialDeleted {
		return CredentialControl{}, c.transition("replace the secret of")
	}
	if err := checkSecretRef(ref); err != nil {
		return CredentialControl{}, err
	}
	if ref == c.r.SecretRef {
		return CredentialControl{}, Invalid("secret_ref", ReasonInvalidValue, "a new secret needs a new reference")
	}
	next := c.changed(at, by)
	next.r.SecretRef = ref
	return next, nil
}

// changed returns the control at its next revision and generation,
// stamped with at and by.
// Edited returns the control at its next revision, stamped at at by by,
// for a change the user made beside the control, such as its budget. The
// generation stays: such a change leaves the attempts in flight their
// outcome. A deleted credential cannot be edited.
func (c CredentialControl) Edited(at time.Time, by PrincipalID) (CredentialControl, error) {
	if c.r.State == CredentialDeleted {
		return CredentialControl{}, c.transition("edit")
	}
	next := c
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, nil
}

func (c CredentialControl) changed(at time.Time, by PrincipalID) CredentialControl {
	next := c
	next.r.Revision++
	next.r.Generation++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next
}

// transition refuses a change the state does not allow, such as resuming
// a credential that is not paused, with [ErrInvalidTransition].
func (c CredentialControl) transition(verb string) error {
	return errx.Classify(&FieldError{
		Field: "state", Reason: ReasonInvalidTransition,
		Message: "cannot " + verb + " a credential that is " + string(c.r.State),
	}, ErrInvalidTransition)
}

// ChangedFields returns the wire names of the fields whose values differ
// between c and next, in a fixed order: name, provider, priority, state,
// paused_until and secret_ref. An audit record keeps these names and
// never the values; the reference names a secret without holding it.
func (c CredentialControl) ChangedFields(next CredentialControl) []string {
	var out []string
	for _, f := range []struct {
		name string
		diff bool
	}{
		{"name", c.r.Name != next.r.Name},
		{"provider", c.r.Provider != next.r.Provider},
		{"priority", c.r.Priority != next.r.Priority},
		{"state", c.r.State != next.r.State},
		{"paused_until", !c.r.PausedUntil.Equal(next.r.PausedUntil)},
		{"secret_ref", c.r.SecretRef != next.r.SecretRef},
	} {
		if f.diff {
			out = append(out, f.name)
		}
	}
	return out
}
