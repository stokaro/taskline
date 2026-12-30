package core

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/ai/inference/anthropic"
	"github.com/stokaro/taskline/internal/ai/inference/openai"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/secrets"
)

// The dispatch of model calls (docs/ai-and-flows.md §3). It is the one
// path from note content to a model. It takes the route that the command
// layer decided from one read of the notes' origins and the credentials
// (application.Service.RouteTasks), ranks the grants by the credentials'
// standing, reserves each attempt against the run and the credential's
// budget, redeems the grant for exactly the notes of the route, reads the
// credential's key for that attempt alone and calls the provider's
// adapter. Each attempt is settled with what the vendor reported, so its
// health and both budgets see it.

// attemptService is what the dispatch needs of the command layer.
type attemptService interface {
	VerifyAnalysisResult(ctx context.Context, ws domain.WorkspaceID, notes []keyrouting.Note, binding application.AnalysisBinding) error
	CredentialStandings(ctx context.Context, ws domain.WorkspaceID) ([]application.CredentialStatus, error)
	ReserveAttempt(ctx context.Context, ws domain.WorkspaceID, req application.AttemptRequest) (application.Attempt, error)
	SettleAttempt(
		ctx context.Context, ws domain.WorkspaceID, id domain.ReservationID, usage domain.AttemptUsage,
		o domain.CredentialOutcome,
	) (application.ManagedCredential, error)
}

// dispatcher sends one logical request to a model through key routing.
type dispatcher struct {
	svc       attemptService
	keys      credentialSecrets
	adapters  map[domain.CredentialProvider]inference.Adapter
	installed *installedAnalysis
}

// newDispatcher returns the dispatch over the command layer and the
// store's inference keys, with an adapter per provider; nil adapters
// means the built-in ones.
func newDispatcher(
	svc attemptService, keys credentialSecrets, adapters map[domain.CredentialProvider]inference.Adapter,
) *dispatcher {
	if adapters == nil {
		adapters = defaultAdapters()
	}
	return &dispatcher{svc: svc, keys: keys, adapters: adapters}
}

// defaultAdapters returns the built-in adapter of each provider.
func defaultAdapters() map[domain.CredentialProvider]inference.Adapter {
	return map[domain.CredentialProvider]inference.Adapter{
		domain.ProviderAnthropic: anthropic.New(nil),
		domain.ProviderOpenAI:    openai.New(nil),
	}
}

// dispatchRequest is one logical note analysis. Each attempt uses the
// same run and sends only the notes in the route.
type dispatchRequest struct {
	GuideTask       domain.TaskID
	Workspace       domain.WorkspaceID
	Run             domain.RunID
	Route           application.TaskRoute
	Model           string
	MaxOutputTokens int
	mode            analysisMode
}

type analysisMode uint8

const (
	excerptMode analysisMode = iota
	flowDraftMode
	proposalMode
	toolMode
	guideMode
)

func (r dispatchRequest) modelRequest() (inference.Request, error) {
	notes := make([]string, 0, len(r.Route.Notes))
	for _, note := range r.Route.Notes {
		notes = append(notes, note.Content)
	}
	content, err := json.Marshal(notes)
	if err != nil {
		return inference.Request{}, err
	}
	system, name, schema := excerptSystem, "taskline_excerpt_v1", excerptSchema
	if r.mode == proposalMode {
		system += "\nOnly the first note is source evidence. A second note is context only. Quote only the first note or abstain."
	}
	if r.mode == guideMode {
		system, name, schema = guideSystem, "taskline_collect_v1", guideSchema
	}
	if r.mode == toolMode {
		system, name, schema = toolSystem, "taskline_tool_v1", toolSchema
	}
	if r.mode == flowDraftMode {
		system, name, schema = flowDraftSystem, "taskline_flow_draft_v1", flowDraftSchema
	}
	return inference.Request{
		Purpose: inference.PurposeAnalysis, Model: r.Model, MaxOutputTokens: r.MaxOutputTokens,
		System:   system,
		Messages: []inference.Message{{Role: inference.RoleUser, Text: string(content)}},
		Schema:   &inference.Schema{Name: name, JSON: []byte(schema)},
	}, nil
}

// errNoCredential classifies a dispatch that found no credential to try
// ([*noCredentialError]).
var errNoCredential = errx.NewSentinel("no credential can serve the request")

// noCredentialError says why a dispatch made no successful attempt: the
// credentials the router refused, those that could not serve, and the
// earliest time one may serve on its own (zero when none will).
type noCredentialError struct {
	Refused  []keyrouting.KeyRefusal
	Excluded []keyrouting.Excluded
	// Deferred records a budget refusal, if any. RetryReason and NextRetry
	// describe the first eligible retry across all granted credentials.
	Deferred    *domain.BudgetDeferredError
	NextRetry   time.Time
	RetryReason string
	// Last is the failure of the last attempt that was sent, if any.
	Last error
}

func (e *noCredentialError) consider(reason string, until time.Time) {
	if e.RetryReason == "" || !until.IsZero() && (e.NextRetry.IsZero() || until.Before(e.NextRetry)) {
		e.RetryReason, e.NextRetry = reason, until
	}
}

func (e *noCredentialError) Error() string {
	s := "no credential can serve the request: " + strconv.Itoa(len(e.Refused)) + " refused, " +
		strconv.Itoa(len(e.Excluded)) + " unavailable"
	if e.Deferred != nil {
		s += ", " + e.Deferred.Error()
	}
	if e.Last != nil {
		s += ", last attempt: " + e.Last.Error()
	}
	return s
}

func (e *noCredentialError) Unwrap() error { return e.Last }

// reservation includes the input bound and the reserved output, including
// framing and any structured-output schema.
func reservation(r inference.Request) int64 {
	return r.InputBound() + int64(r.MaxOutputTokens)
}

type dispatchResult struct {
	inference.Response
	Binding application.AnalysisBinding
}

// dispatch makes the attempts of one logical request in the order of the
// ranking, until one succeeds or a failure ends the request. A failure
// that says the key or its account cannot serve now (an invalid key,
// quota, a rate limit or a transient failure) falls back to the next
// grant; any other failure is the request's own and returns. The run's
// budget bounds every attempt, so the fallback never exceeds it.
func (d *dispatcher) dispatch(ctx context.Context, req dispatchRequest) (dispatchResult, error) {
	call, err := req.modelRequest()
	if err != nil {
		return dispatchResult{}, err
	}
	if validationErr := call.Validate(); validationErr != nil {
		return dispatchResult{}, validationErr
	}
	ranking, keys, err := d.rank(ctx, req)
	if err != nil {
		return dispatchResult{}, err
	}
	failure := &noCredentialError{Refused: req.Route.Decision.Refusals(), Excluded: ranking.Excluded}
	tokens := reservation(call)
	if d.installed != nil {
		tokens = installedTokens
	}
	for i := range ranking.Usable {
		g := &ranking.Usable[i]
		resp, next, err := d.attempt(ctx, req, g, call, tokens)
		if err == nil {
			return resp, nil
		}
		if !next {
			return dispatchResult{}, err
		}
		if dd, ok := errors.AsType[*domain.BudgetDeferredError](err); ok {
			failure.Deferred = dd
			failure.consider(string(dd.Reason), dd.Until)
			continue
		}
		if unavailable, ok := errors.AsType[*application.CredentialUnavailableError](err); ok {
			failure.Excluded = append(failure.Excluded, keyrouting.Excluded{
				Credential: g.CredentialID(), Reason: unavailable.Reason, Until: unavailable.Until,
			})
			continue
		}
		failure.Last = err
	}
	// A provider failure can put a formerly usable credential into
	// backoff. Only grants from this request may influence its retry.
	if failure.Last != nil {
		if current, updated, rankErr := d.rank(ctx, req); rankErr == nil {
			keys = updated
			failure.Excluded = current.Excluded
		}
	}
	for i := range failure.Excluded {
		item := &failure.Excluded[i]
		failure.consider(retryForKey(item, keys[item.Credential], tokens))
	}
	return dispatchResult{}, errx.Classify(failure, errNoCredential)
}

// retryForKey intersects a manual pause, the health cooldown and the budget
// window of one credential before comparing it with alternative keys.
func retryForKey(item *keyrouting.Excluded, key *application.ManagedCredential, tokens int64) (string, time.Time) {
	reason, until := string(item.Reason), item.Until
	if key == nil || until.IsZero() {
		return reason, until
	}
	if after := domain.AvailabilityAt(key.Control, key.Health, until); !after.Usable {
		reason, until = string(after.Reason), after.Until
		if until.IsZero() {
			return reason, until
		}
	}
	// Reserve is a value operation. Discard its result, never write a hold.
	_, err := key.Budget.Reserve(tokens, until)
	if deferred, ok := errors.AsType[*domain.BudgetDeferredError](err); ok {
		return string(deferred.Reason), deferred.Until
	}
	return reason, until
}

func (d *dispatcher) rank(ctx context.Context, req dispatchRequest) (
	keyrouting.Ranking, map[domain.CredentialID]*application.ManagedCredential, error,
) {
	standings, err := d.svc.CredentialStandings(ctx, req.Workspace)
	if err != nil {
		return keyrouting.Ranking{}, nil, err
	}
	keys := make(map[domain.CredentialID]*application.ManagedCredential, len(standings))
	standing := make(map[domain.CredentialID]keyrouting.Standing, len(standings))
	for i := range standings {
		st := &standings[i]
		keys[st.Eligibility.ID()] = &st.Credential
		standing[st.Eligibility.ID()] = keyrouting.Standing{
			Availability: st.Availability, Priority: st.Credential.Control.Record().Priority,
		}
	}
	return keyrouting.Rank(req.Route.Decision.Grants(), standing), keys, nil
}

// attempt makes one attempt with the grant g. It reports whether the
// dispatch should try the next grant after a failure.
func (d *dispatcher) attempt(
	ctx context.Context, req dispatchRequest, g *keyrouting.Grant, call inference.Request, tokens int64,
) (dispatchResult, bool, error) {
	if !d.servesEndpoint(g.Endpoint()) {
		return dispatchResult{}, false, errNoCredential
	}
	cred, err := g.Redeem(req.Route.Notes)
	if err != nil {
		return dispatchResult{}, false, err
	}
	if cred.Workspace() != req.Workspace {
		return dispatchResult{}, false, keyrouting.ErrGrantMismatch
	}
	a, err := d.svc.ReserveAttempt(ctx, req.Workspace, application.AttemptRequest{
		AssistanceTask: req.GuideTask, Run: req.Run, Credential: cred.ID(), Tokens: tokens,
		EligibilityRevision: cred.Revision(), Notes: req.Route.Notes,
	})
	if err != nil {
		if dd, ok := errors.AsType[*domain.BudgetDeferredError](err); ok {
			// A run's limits end the request; a credential's budget
			// leaves the next credential to try.
			return dispatchResult{}, !dd.Reason.Final(), err
		}
		return dispatchResult{}, errors.Is(err, application.ErrCredentialUnavailable), err
	}
	if d.installed != nil {
		return d.installed.attempt(ctx, d.svc, req, call, a, cred)
	}
	// The attempt is settled whatever happens to ctx from here.
	settleCtx := context.WithoutCancel(ctx)
	adapter := d.adapters[a.Provider]
	key, err := d.keys.key(ctx, a.SecretRef)
	if err != nil || adapter == nil {
		o := domain.CredentialOutcome{}
		if errors.Is(err, secrets.ErrNotFound) {
			o = domain.CredentialOutcome{Failure: domain.FailureCredential, Reason: "the key is missing from the secret store"}
		}
		if err == nil {
			err = errors.New("no adapter serves the provider " + string(a.Provider))
		}
		_, serr := d.svc.SettleAttempt(settleCtx, req.Workspace, a.Reservation,
			domain.AttemptUsage{Accounting: domain.UsageMeasured}, o)
		return dispatchResult{}, o.Failure != "", errors.Join(err, serr)
	}
	binding := application.AnalysisBinding{
		Credential: cred.ID(), EligibilityRevision: cred.Revision(), Generation: a.Generation,
	}
	// Reading the secret may block on the platform store. Recheck after it
	// returns, so an organization move while it waited cannot reach a model.
	if verifyErr := d.svc.VerifyAnalysisResult(ctx, req.Workspace, req.Route.Notes, binding); verifyErr != nil {
		_, settleErr := d.svc.SettleAttempt(settleCtx, req.Workspace, a.Reservation,
			domain.AttemptUsage{Accounting: domain.UsageMeasured}, domain.CredentialOutcome{})
		return dispatchResult{}, false, errors.Join(verifyErr, settleErr)
	}
	call.Model = cred.Model()
	resp, err := adapter.Complete(ctx, inference.Call{Endpoint: cred.Endpoint(), Key: key, Request: call})
	usage, o, next := judge(resp, err)
	if _, serr := d.svc.SettleAttempt(settleCtx, req.Workspace, a.Reservation, usage, o); serr != nil {
		return dispatchResult{}, false, errors.Join(err, serr)
	}
	if err != nil {
		return dispatchResult{}, next, err
	}
	return dispatchResult{Response: resp, Binding: binding}, false, nil
}

// judge maps the end of an attempt to its usage, the outcome for the
// credential's health and whether the dispatch should try the next grant.
func judge(resp inference.Response, err error) (domain.AttemptUsage, domain.CredentialOutcome, bool) {
	if err == nil {
		return usageOf(resp.Usage), domain.CredentialOutcome{Success: true}, false
	}
	var e *inference.Error
	if !errors.As(err, &e) {
		// An adapter returns only its own errors; anything else may have
		// reached the vendor.
		return domain.AttemptUsage{Accounting: domain.UsageUnavailable}, domain.CredentialOutcome{}, false
	}
	usage := usageOf(e.Usage)
	o := domain.CredentialOutcome{RetryAfter: e.RetryAfter, Reason: reasonOf(e)}
	switch e.Class {
	case inference.ClassCredential:
		o.Failure = domain.FailureCredential
	case inference.ClassQuota:
		o.Failure = domain.FailureQuota
	case inference.ClassRateLimit:
		o.Failure = domain.FailureRateLimit
	case inference.ClassTransient:
		o.Failure = domain.FailureTransient
	case inference.ClassUncertain:
		// The vendor may have processed the request; the caller decides
		// whether to spend the run's budget on another attempt.
		o.Failure = domain.FailureUncertain
		return usage, o, false
	case inference.ClassRequest, inference.ClassCapability, inference.ClassOutput, inference.ClassCanceled:
		// The request's own failure says nothing about the key.
		return usage, domain.CredentialOutcome{}, false
	default:
		return usage, domain.CredentialOutcome{}, false
	}
	return usage, o, true
}

// reasonOf describes a failed attempt for the credential's status: the
// class, the vendor's code when it is a plain token and the HTTP status,
// never the underlying error, which may quote a URL or the request.
func reasonOf(e *inference.Error) string {
	s := string(e.Class)
	if code := inference.VendorToken(e.Code); code != "" {
		s += ": " + code
	}
	if e.Status != 0 {
		s += " (HTTP " + strconv.Itoa(e.Status) + ")"
	}
	return s
}

// usageOf converts an adapter's usage.
func usageOf(u inference.Usage) domain.AttemptUsage {
	a := domain.AttemptUsage{Accounting: domain.UsageUnavailable, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens}
	switch u.Accounting {
	case inference.AccountingMeasured:
		a.Accounting = domain.UsageMeasured
	case inference.AccountingEstimated:
		a.Accounting = domain.UsageEstimated
	case inference.AccountingUnavailable:
		return a
	}
	return a
}
