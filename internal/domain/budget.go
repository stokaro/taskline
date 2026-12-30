package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/go-extras/errx"
)

// The budgets of model use (P1-14, docs/refresh-and-reconciliation.md §6).
// Two budgets bound every attempt, and an attempt reserves against both in
// one transaction before it is sent:
//
//   - a credential's budget: tokens per window of the provider account
//     behind the credential, and attempts in flight at once. It is shared
//     by every acquisition, analysis and refresh that uses the credential.
//   - a run's budget: the attempts, tokens and time of one logical request,
//     shared by every attempt of it, whichever credential or provider each
//     uses. A retry, another key or a fallback provider reserves against
//     the same run, so none of them resets it.
//
// After the attempt the reservation is settled with what the vendor
// counted. Usage that is estimated is charged as estimated, and usage the
// vendor did not report keeps the whole reservation: unknown use is never
// counted as free.

type (
	runTag         struct{}
	reservationTag struct{}
)

// RunID identifies a logical request to a model: one acquisition, one
// analysis or one refresh, with every attempt it takes.
type RunID = ID[runTag]

// ParseRunID parses a lowercase canonical UUIDv4 string.
func ParseRunID(s string) (RunID, error) { return parseID[runTag](s) }

// RunIDFrom checks that u is a UUIDv4 and returns it as a run ID.
func RunIDFrom(u uuid.UUID) (RunID, error) { return idFrom[runTag](u) }

// ReservationID identifies the reservation of one attempt.
type ReservationID = ID[reservationTag]

// ParseReservationID parses a lowercase canonical UUIDv4 string.
func ParseReservationID(s string) (ReservationID, error) { return parseID[reservationTag](s) }

// ReservationIDFrom checks that u is a UUIDv4 and returns it as a
// reservation ID.
func ReservationIDFrom(u uuid.UUID) (ReservationID, error) { return idFrom[reservationTag](u) }

// InferencePurpose separates model-mediated acquisition from analysis;
// budgets and status count them apart.
type InferencePurpose string

// Inference purposes.
const (
	PurposeAcquisition InferencePurpose = "acquisition"
	PurposeAnalysis    InferencePurpose = "analysis"
)

// Valid reports whether p is a defined purpose.
func (p InferencePurpose) Valid() bool {
	return p == PurposeAcquisition || p == PurposeAnalysis
}

// UsageAccounting says how far the usage of an attempt is known.
type UsageAccounting string

// Usage accountings.
const (
	// UsageMeasured is the vendor's final count, or zero for an attempt
	// that never reached it.
	UsageMeasured UsageAccounting = "measured"
	// UsageEstimated is a count the vendor did not finish, bounded from
	// above by the request's output bound.
	UsageEstimated UsageAccounting = "estimated"
	// UsageUnavailable is an attempt that reached the vendor and reported
	// nothing; it is charged its whole reservation.
	UsageUnavailable UsageAccounting = "unavailable"
)

// Valid reports whether a is a defined accounting.
func (a UsageAccounting) Valid() bool {
	return a == UsageMeasured || a == UsageEstimated || a == UsageUnavailable
}

// AttemptUsage is what an attempt consumed or may have consumed.
type AttemptUsage struct {
	Accounting   UsageAccounting
	InputTokens  int64
	OutputTokens int64
}

// Charge returns the token charge for an attempt: its measured or estimated
// count, or the whole
// reservation when the vendor reported nothing. An estimate is charged at
// least as reported, even above the reservation.
func (u AttemptUsage) Charge(reserved int64) int64 {
	if u.Accounting == UsageUnavailable {
		return reserved
	}
	return max(u.InputTokens, 0) + max(u.OutputTokens, 0)
}

// check refuses a usage that cannot be charged.
func (u AttemptUsage) check() error {
	if !u.Accounting.Valid() {
		return Invalid("accounting", ReasonInvalidValue, "unknown usage accounting "+strconv.Quote(string(u.Accounting)))
	}
	if u.InputTokens < 0 || u.OutputTokens < 0 {
		return Invalid("usage", ReasonInvalidValue, "a token count is negative")
	}
	return nil
}

// BudgetDeferral says why the budgets refuse an attempt now.
type BudgetDeferral string

// Budget deferrals. Work they refuse stays queued with the reason and,
// where one exists, the time it may go on.
const (
	// DeferredCredentialBudget: the credential's window has no tokens
	// left. Until is the next window, or zero if the limit cannot fit this request.
	DeferredCredentialBudget BudgetDeferral = "credential_budget" // #nosec G101 -- public budget reason, no secret material.
	// DeferredCredentialBusy: the credential has its most attempts in
	// flight; one may go on when one of them ends.
	DeferredCredentialBusy BudgetDeferral = "credential_busy" // #nosec G101 -- public budget reason, no secret material.
	// DeferredRunTokens: the run has no tokens left. Nothing renews them.
	DeferredRunTokens BudgetDeferral = "run_tokens"
	// DeferredRunAttempts: the run took its last attempt.
	DeferredRunAttempts BudgetDeferral = "run_attempts"
	// DeferredRunDeadline: the run's time is up.
	DeferredRunDeadline BudgetDeferral = "run_deadline"
)

// BudgetDeferrals returns every deferral.
func BudgetDeferrals() []BudgetDeferral {
	return []BudgetDeferral{
		DeferredCredentialBudget, DeferredCredentialBusy, DeferredRunTokens, DeferredRunAttempts, DeferredRunDeadline,
	}
}

// Final reports whether the deferral ends the run: no later time lifts it.
func (d BudgetDeferral) Final() bool {
	return d == DeferredRunTokens || d == DeferredRunAttempts || d == DeferredRunDeadline
}

// ErrBudgetDeferred classifies a [*BudgetDeferredError].
var ErrBudgetDeferred = errx.NewSentinel("the budget defers the attempt")

// BudgetDeferredError refuses an attempt the budgets do not cover. Until
// is when the attempt may go on, and zero when no time lifts it: a busy
// credential frees up when an attempt ends, and a run's limits never
// renew.
type BudgetDeferredError struct {
	Reason BudgetDeferral
	Until  time.Time
}

func (e *BudgetDeferredError) Error() string {
	s := "the budget defers the attempt: " + string(e.Reason)
	if !e.Until.IsZero() {
		s += " until " + e.Until.Format(time.RFC3339)
	}
	return s
}

func deferred(reason BudgetDeferral, until time.Time) error {
	return errx.Classify(&BudgetDeferredError{Reason: reason, Until: until}, ErrBudgetDeferred)
}

// Budget limits.
const (
	// MaxBudgetTokens is the largest token limit a budget takes.
	MaxBudgetTokens = int64(1) << 40
	// MaxInFlight is the most attempts a credential may have in flight.
	MaxInFlight = 1000
	// MinBudgetWindow and MaxBudgetWindow bound a credential's window.
	MinBudgetWindow = time.Minute
	MaxBudgetWindow = 31 * 24 * time.Hour
	// MaxRunAttempts is the most attempts a run may take.
	MaxRunAttempts = 100
	// MaxRunDuration is the longest a run may last.
	MaxRunDuration = 24 * time.Hour
)

// CredentialBudgetRecord is a credential's budget and the use of its
// current window as plain fields. A zero limit is no limit.
type CredentialBudgetRecord struct {
	Credential  CredentialID
	WorkspaceID WorkspaceID
	Revision    Revision
	// Window is the length of a window, and WindowTokens the tokens it
	// allows; with no token limit the window still counts the use.
	Window       time.Duration
	WindowTokens int64
	// MaxInFlight is the most attempts in flight at once.
	MaxInFlight int
	// WindowStart begins the current window. Spent is what the settled
	// attempts of the window were charged; Reserved is what the open
	// reservations hold, whichever window they began in.
	WindowStart time.Time
	Spent       int64
	Reserved    int64
	InFlight    int
	UpdatedAt   time.Time
}

// DefaultBudgetWindow is the window of a credential whose budget names
// none.
const DefaultBudgetWindow = 24 * time.Hour

// CredentialBudget is a credential's budget. It is a value; its changes
// return a new one.
type CredentialBudget struct{ r CredentialBudgetRecord }

// NewCredentialBudget returns the budget of a credential with no limits,
// its first window beginning at at.
func NewCredentialBudget(ws WorkspaceID, id CredentialID, at time.Time) CredentialBudget {
	at = Instant(at)
	return CredentialBudget{r: CredentialBudgetRecord{
		Credential: id, WorkspaceID: ws, Revision: 1, Window: DefaultBudgetWindow, WindowStart: at, UpdatedAt: at,
	}}
}

// RestoreCredentialBudget rebuilds a stored budget and checks it.
func RestoreCredentialBudget(r CredentialBudgetRecord) (CredentialBudget, error) {
	if err := checkCredentialBudget(r); err != nil {
		return CredentialBudget{}, errx.ClassifyNew(
			"restore credential budget "+r.Credential.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.WindowStart, r.UpdatedAt = Instant(r.WindowStart), Instant(r.UpdatedAt)
	return CredentialBudget{r: r}, nil
}

func checkCredentialBudget(r CredentialBudgetRecord) error {
	if r.Credential.IsZero() || r.WorkspaceID.IsZero() {
		return errors.New("the credential or workspace ID is missing")
	}
	if r.Revision < 1 || r.WindowStart.IsZero() || r.UpdatedAt.IsZero() {
		return errors.New("the revision, the window start or the update time is missing")
	}
	if err := checkLimits(r.Window, r.WindowTokens, r.MaxInFlight); err != nil {
		return err
	}
	if r.Spent < 0 || r.Reserved < 0 || r.InFlight < 0 {
		return errors.New("a use count is negative")
	}
	return nil
}

func checkLimits(window time.Duration, tokens int64, inFlight int) error {
	if window < MinBudgetWindow || window > MaxBudgetWindow {
		return Invalid("window", ReasonInvalidValue, "the window is not between a minute and 31 days")
	}
	if tokens < 0 || tokens > MaxBudgetTokens {
		return Invalid("window_tokens", ReasonInvalidValue, "the token limit is out of range")
	}
	if inFlight < 0 || inFlight > MaxInFlight {
		return Invalid("max_in_flight", ReasonInvalidValue, "the in-flight limit is out of range")
	}
	return nil
}

// Record returns the budget as plain fields.
func (b CredentialBudget) Record() CredentialBudgetRecord { return b.r }

// Revision returns the budget's revision.
func (b CredentialBudget) Revision() Revision { return b.r.Revision }

// SetLimits returns the budget with new limits. The current window keeps
// its start and use; a shorter window ends it at its new end.
func (b CredentialBudget) SetLimits(window time.Duration, tokens int64, inFlight int, at time.Time) (CredentialBudget, error) {
	if err := checkLimits(window, tokens, inFlight); err != nil {
		return CredentialBudget{}, err
	}
	next := b.changed(at)
	next.r.Window, next.r.WindowTokens, next.r.MaxInFlight = window, tokens, inFlight
	return next.rolled(Instant(at)), nil
}

// changed returns a copy with the next revision, updated at at.
func (b CredentialBudget) changed(at time.Time) CredentialBudget {
	next := b
	next.r.Revision++
	next.r.UpdatedAt = Instant(at)
	return next
}

// rolled returns the budget in the window that holds at: the windows that
// ended are skipped whole, and Spent starts again. Open reservations stay,
// so the attempts in flight across a window's end still count.
func (b CredentialBudget) rolled(at time.Time) CredentialBudget {
	end := b.r.WindowStart.Add(b.r.Window)
	if at.Before(end) {
		return b
	}
	elapsed := at.Sub(b.r.WindowStart)
	b.r.WindowStart = b.r.WindowStart.Add(elapsed - elapsed%b.r.Window)
	b.r.Spent = 0
	return b
}

// WindowEnd returns the end of the window that holds at.
func (b CredentialBudget) WindowEnd(at time.Time) time.Time {
	r := b.rolled(Instant(at)).r
	return r.WindowStart.Add(r.Window)
}

// Remaining returns the tokens left in the window that holds at, and
// whether the budget limits them.
func (b CredentialBudget) Remaining(at time.Time) (int64, bool) {
	r := b.rolled(Instant(at)).r
	if r.WindowTokens == 0 {
		return 0, false
	}
	return max(r.WindowTokens-r.Spent-r.Reserved, 0), true
}

// Reserve returns the budget with tokens reserved for one attempt that
// begins at at, or a [*BudgetDeferredError] when the window or the
// in-flight limit leaves no room.
func (b CredentialBudget) Reserve(tokens int64, at time.Time) (CredentialBudget, error) {
	if tokens <= 0 || tokens > MaxBudgetTokens {
		return CredentialBudget{}, Invalid("tokens", ReasonInvalidValue, "an attempt reserves 1 or more tokens")
	}
	at = Instant(at)
	next := b.changed(at).rolled(at)
	r := &next.r
	if r.MaxInFlight > 0 && r.InFlight >= r.MaxInFlight {
		return CredentialBudget{}, deferred(DeferredCredentialBusy, time.Time{})
	}
	if r.WindowTokens > 0 && r.Spent+r.Reserved+tokens > r.WindowTokens {
		// A window rollover releases only settled charges. A request
		// larger than the limit needs a different budget or input.
		if tokens > r.WindowTokens {
			return CredentialBudget{}, deferred(DeferredCredentialBudget, time.Time{})
		}
		return CredentialBudget{}, deferred(DeferredCredentialBudget, r.WindowStart.Add(r.Window))
	}
	r.Reserved += tokens
	r.InFlight++
	return next, nil
}

// Settle releases the reservation and charges the attempt to the budget
// window that contains the settlement time.
func (b CredentialBudget) Settle(reserved, charged int64, at time.Time) CredentialBudget {
	at = Instant(at)
	next := b.changed(at).rolled(at)
	next.r.Reserved = max(next.r.Reserved-reserved, 0)
	next.r.InFlight = max(next.r.InFlight-1, 0)
	next.r.Spent += max(charged, 0)
	return next
}

// RunState says whether a run takes attempts.
type RunState string

// Run states.
const (
	RunOpen  RunState = "open"
	RunEnded RunState = "ended"
)

// RunStates returns every run state.
func RunStates() []RunState { return []RunState{RunOpen, RunEnded} }

// Valid reports whether s is a defined state.
func (s RunState) Valid() bool { return slices.Contains(RunStates(), s) }

// InferenceRunRecord is a run and its use as plain fields.
type InferenceRunRecord struct {
	Reanalysis  string
	ID          RunID
	WorkspaceID WorkspaceID
	Revision    Revision
	Purpose     InferencePurpose
	State       RunState
	// MaxAttempts, MaxTokens and Deadline are the run's limits; every run
	// has all three.
	MaxAttempts int
	MaxTokens   int64
	Deadline    time.Time
	// Attempts counts the reservations, settled or open. Spent is what the
	// settled ones were charged, and Reserved what the open ones hold.
	Attempts  int
	Spent     int64
	Reserved  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NewInferenceRun is the input of [CreateInferenceRun].
type NewInferenceRun struct {
	Reanalysis  string
	ID          RunID
	WorkspaceID WorkspaceID
	Purpose     InferencePurpose
	MaxAttempts int
	MaxTokens   int64
	// Duration is how long the run may take from its creation.
	Duration time.Duration
}

// InferenceRun is a logical request with its budget. It is a value; its
// changes return a new one.
type InferenceRun struct{ r InferenceRunRecord }

// CreateInferenceRun checks the input and returns an open run created at
// at.
func CreateInferenceRun(in NewInferenceRun, at time.Time) (InferenceRun, error) {
	if in.ID.IsZero() || in.WorkspaceID.IsZero() {
		return InferenceRun{}, Invalid("id", ReasonRequired, "the run or workspace ID is missing")
	}
	if !validRunReason(in.Purpose, in.Reanalysis) {
		return InferenceRun{}, Invalid("reanalysis", ReasonInvalidValue, "use model_changed or review for analysis only")
	}
	if !in.Purpose.Valid() {
		return InferenceRun{}, Invalid("purpose", ReasonInvalidValue, "unknown purpose "+strconv.Quote(string(in.Purpose)))
	}
	if in.MaxAttempts < 1 || in.MaxAttempts > MaxRunAttempts {
		return InferenceRun{}, Invalid("max_attempts", ReasonInvalidValue, "a run takes 1 to 100 attempts")
	}
	if in.MaxTokens < 1 || in.MaxTokens > MaxBudgetTokens {
		return InferenceRun{}, Invalid("max_tokens", ReasonInvalidValue, "the token limit is out of range")
	}
	if in.Duration <= 0 || in.Duration > MaxRunDuration {
		return InferenceRun{}, Invalid("duration", ReasonInvalidValue, "a run lasts more than nothing and at most a day")
	}
	at = Instant(at)
	return InferenceRun{r: InferenceRunRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Purpose: in.Purpose, State: RunOpen, Reanalysis: in.Reanalysis,
		MaxAttempts: in.MaxAttempts, MaxTokens: in.MaxTokens, Deadline: Instant(at.Add(in.Duration)),
		CreatedAt: at, UpdatedAt: at,
	}}, nil
}

func validRunReason(purpose InferencePurpose, reason string) bool {
	return reason == "" || purpose == PurposeAnalysis && slices.Contains([]string{"model_changed", "review"}, reason)
}

// RestoreInferenceRun rebuilds a stored run and checks it.
func RestoreInferenceRun(r InferenceRunRecord) (InferenceRun, error) {
	if err := checkRun(r); err != nil {
		return InferenceRun{}, errx.ClassifyNew("restore inference run "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.Deadline, r.CreatedAt, r.UpdatedAt = Instant(r.Deadline), Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return InferenceRun{r: r}, nil
}

func checkRun(r InferenceRunRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() {
		return errors.New("the run or workspace ID is missing")
	}
	if r.Revision < 1 || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() || !r.Deadline.After(r.CreatedAt) {
		return errors.New("the revision, the times or the deadline are missing or out of order")
	}
	if !r.Purpose.Valid() || !r.State.Valid() || !validRunReason(r.Purpose, r.Reanalysis) {
		return errors.New("unknown purpose or state")
	}
	return checkRunLimits(r)
}

func checkRunLimits(r InferenceRunRecord) error {
	if r.MaxAttempts < 1 || r.MaxAttempts > MaxRunAttempts || r.MaxTokens < 1 || r.MaxTokens > MaxBudgetTokens {
		return errors.New("a limit is out of range")
	}
	if r.Attempts < 0 || r.Attempts > r.MaxAttempts || r.Spent < 0 || r.Reserved < 0 {
		return errors.New("a use count is out of range")
	}
	return nil
}

// Record returns the run as plain fields.
func (r InferenceRun) Record() InferenceRunRecord { return r.r }

// ID returns the run's ID.
func (r InferenceRun) ID() RunID { return r.r.ID }

// Revision returns the run's revision.
func (r InferenceRun) Revision() Revision { return r.r.Revision }

func (r InferenceRun) changed(at time.Time) InferenceRun {
	next := r
	next.r.Revision++
	next.r.UpdatedAt = Instant(at)
	return next
}

// Reserve returns the run with one more attempt holding tokens, or a
// [*BudgetDeferredError] when the run has ended, its time is up, it took
// its last attempt, or the tokens would exceed what is left. The limits
// count every attempt of the run, whatever credential it uses.
func (r InferenceRun) Reserve(tokens int64, at time.Time) (InferenceRun, error) {
	if tokens <= 0 || tokens > MaxBudgetTokens {
		return InferenceRun{}, Invalid("tokens", ReasonInvalidValue, "an attempt reserves 1 or more tokens")
	}
	at = Instant(at)
	if r.r.State != RunOpen {
		return InferenceRun{}, Invalid("run", ReasonInvalidTransition, "the run has ended")
	}
	if !at.Before(r.r.Deadline) {
		return InferenceRun{}, deferred(DeferredRunDeadline, time.Time{})
	}
	if r.r.Attempts >= r.r.MaxAttempts {
		return InferenceRun{}, deferred(DeferredRunAttempts, time.Time{})
	}
	if r.r.Spent+r.r.Reserved+tokens > r.r.MaxTokens {
		return InferenceRun{}, deferred(DeferredRunTokens, time.Time{})
	}
	next := r.changed(at)
	next.r.Attempts++
	next.r.Reserved += tokens
	return next, nil
}

// Settle releases the reservation and charges the attempt to the run. A
// charge above the reservation still counts in full, so the run may
// end above its limit and refuse further attempts.
func (r InferenceRun) Settle(reserved, charged int64, at time.Time) InferenceRun {
	next := r.changed(at)
	next.r.Reserved = max(next.r.Reserved-reserved, 0)
	next.r.Spent += max(charged, 0)
	return next
}

// End returns the run ended at at: it takes no more attempts. Its open
// reservations still settle.
func (r InferenceRun) End(at time.Time) InferenceRun {
	if r.r.State == RunEnded {
		return r
	}
	next := r.changed(at)
	next.r.State = RunEnded
	return next
}

// ReservationState says whether an attempt's reservation is settled.
type ReservationState string

// Reservation states.
const (
	ReservationOpen    ReservationState = "open"
	ReservationSettled ReservationState = "settled"
)

// ReservationRecord is the reservation of one attempt as plain fields.
type ReservationRecord struct {
	ID          ReservationID
	WorkspaceID WorkspaceID
	Run         RunID
	Credential  CredentialID
	// Generation is the credential generation the attempt was reserved
	// under; its outcome counts for that generation's health only.
	Generation int64
	// Probe marks the attempt that holds the credential's probe.
	Probe  bool
	Tokens int64
	State  ReservationState
	// Accounting and Charged are set when the reservation is settled.
	Accounting UsageAccounting
	Charged    int64
	CreatedAt  time.Time
	SettledAt  time.Time
}

// Reservation is the reservation of one attempt.
type Reservation struct{ r ReservationRecord }

// NewReservation returns an open reservation of tokens for an attempt
// with the credential of generation, in run.
func NewReservation(
	id ReservationID, run InferenceRun, c CredentialControl, probe bool, tokens int64, at time.Time,
) Reservation {
	return Reservation{r: ReservationRecord{
		ID: id, WorkspaceID: run.r.WorkspaceID, Run: run.r.ID, Credential: c.ID(), Generation: c.Generation(),
		Probe: probe, Tokens: tokens, State: ReservationOpen, CreatedAt: Instant(at),
	}}
}

// RestoreReservation rebuilds a stored reservation and checks it.
func RestoreReservation(r ReservationRecord) (Reservation, error) {
	if err := checkReservation(r); err != nil {
		return Reservation{}, errx.ClassifyNew("restore reservation "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt, r.SettledAt = Instant(r.CreatedAt), instantOrZero(r.SettledAt)
	return Reservation{r: r}, nil
}

func checkReservation(r ReservationRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() || r.Run.IsZero() || r.Credential.IsZero() {
		return errors.New("an ID is missing")
	}
	if r.Generation < 1 || r.Tokens < 1 || r.CreatedAt.IsZero() || r.Charged < 0 {
		return errors.New("the generation, the tokens, the charge or the creation time is out of range")
	}
	return checkReservationSettlement(r)
}

func checkReservationSettlement(r ReservationRecord) error {
	switch r.State {
	case ReservationOpen:
		if r.Accounting != "" || r.Charged != 0 || !r.SettledAt.IsZero() {
			return errors.New("an open reservation has a settlement")
		}
	case ReservationSettled:
		if !r.Accounting.Valid() || r.SettledAt.IsZero() {
			return errors.New("a settled reservation has no accounting or time")
		}
	default:
		return errors.New("unknown reservation state " + strconv.Quote(string(r.State)))
	}
	return nil
}

// Record returns the reservation as plain fields.
func (r Reservation) Record() ReservationRecord { return r.r }

// ID returns the reservation's ID.
func (r Reservation) ID() ReservationID { return r.r.ID }

// Settle records usage and its charge ([AttemptUsage.Charge]). A settled
// reservation cannot be settled again.
func (r Reservation) Settle(u AttemptUsage, at time.Time) (Reservation, error) {
	if r.r.State != ReservationOpen {
		return Reservation{}, Invalid("reservation", ReasonInvalidTransition, "the reservation is settled")
	}
	if err := u.check(); err != nil {
		return Reservation{}, err
	}
	next := r
	next.r.State, next.r.Accounting, next.r.Charged = ReservationSettled, u.Accounting, u.Charge(r.r.Tokens)
	next.r.SettledAt = Instant(at)
	return next, nil
}
