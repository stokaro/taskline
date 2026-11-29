// Package keyrouting makes the two routing decisions of
// docs/security-and-policy.md §1 that depend on whose content is
// involved: which inference credentials may process a request
// ([Decide], [Route]) and which source access profile may acquire a
// resource ([SelectProfile], [SelectAcquisition]).
//
// It is the only place either decision is made. An inference adapter
// takes a [Grant] and an acquisition job takes an [AcquisitionGrant]; both
// have unexported fields, so only this package builds them, and their zero
// values grant nothing. The internal/archtest rules keep inference
// adapters away from storage and the secret store, so an adapter has no
// other way to pick a key.
//
// Neither decision keeps state. Each call decides from the records and
// origins it is given or reads, so a change to a credential, a profile, a
// connection, an organization's personal sources setting or a note's
// organization applies to the next call. A grant is for one dispatch and
// is not stored. Revalidating work that was queued before such a change
// comes with the durable source queue (P1-07) and the flow runtime
// (P1-18).
//
// The package is pure: it imports only the standard library and the
// domain, so property tests can check it without a store.
package keyrouting

import (
	"context"
	"slices"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Request is one inference call to route: who runs it, where, with which
// model and endpoint, and the origins of every note whose content it
// carries.
type Request struct {
	Workspace domain.WorkspaceID
	// Principal is the execution principal the call runs for.
	Principal domain.PrincipalID
	Model     string
	Endpoint  string
	// Notes are the origins of each note in the request, read when the
	// request is built ([domain.NoteOrigins]). A request built from
	// several notes, or from derived material, lists each of them.
	Notes []domain.NoteOrigins
}

// check refuses a request that names no workspace, principal, model or
// endpoint, or carries no note. A request with no note would make every
// organization key eligible by default, so it is refused rather than
// routed.
func (r Request) check() error {
	switch {
	case r.Workspace.IsZero():
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case r.Principal.IsZero():
		return domain.Invalid("principal_id", domain.ReasonRequired, "the execution principal is missing")
	case r.Model == "":
		return domain.Invalid("model", domain.ReasonRequired, "the model is missing")
	case r.Endpoint == "":
		return domain.Invalid("endpoint", domain.ReasonRequired, "the endpoint is missing")
	case len(r.Notes) == 0:
		return domain.Invalid("notes", domain.ReasonRequired, "the request carries no note")
	}
	return nil
}

// KeyReason says why a credential may not serve a request.
type KeyReason string

// Key refusal reasons, in the order [Decide] checks them.
const (
	// KeyInvalid is a candidate of no known scope, such as the zero
	// value.
	KeyInvalid KeyReason = "invalid"
	// KeyWorkspace is a credential bound to another workspace.
	KeyWorkspace KeyReason = "workspace"
	// KeyPrincipal is a credential bound to another execution principal.
	KeyPrincipal KeyReason = "principal"
	// KeyModel is a credential that may not call the model.
	KeyModel KeyReason = "model"
	// KeyEndpoint is a credential that may not call the endpoint.
	KeyEndpoint KeyReason = "endpoint"
	// KeyScope is an organization credential and a request with a note
	// that is not wholly its organization's: personal, mixed, of unknown
	// origin, of another organization, or moved out of the organization.
	KeyScope KeyReason = "scope"
)

// KeyRefusal is a candidate credential that may not serve a request, and
// why.
type KeyRefusal struct {
	Credential domain.CredentialID
	Reason     KeyReason
}

// Grant lets one inference call use one credential. Only [Decide] builds
// one; the zero Grant grants nothing.
type Grant struct {
	credential domain.CredentialEligibility
	workspace  domain.WorkspaceID
	principal  domain.PrincipalID
	model      string
	endpoint   string
}

// ErrNoGrant classifies the use of a Grant that [Decide] did not build.
var ErrNoGrant = errx.NewSentinel("no credential grant")

// Credential returns the credential the grant lets the call use, or an
// error classified [ErrNoGrant] for the zero Grant. An adapter calls it
// before it resolves any secret.
func (g Grant) Credential() (domain.CredentialEligibility, error) {
	if g.IsZero() {
		return domain.CredentialEligibility{}, errx.ClassifyNew("the grant names no credential", ErrNoGrant)
	}
	return g.credential, nil
}

// IsZero reports whether g is the zero Grant, which grants nothing.
func (g Grant) IsZero() bool { return g.credential.ID().IsZero() }

// Workspace returns the workspace of the call the grant was decided for.
func (g Grant) Workspace() domain.WorkspaceID { return g.workspace }

// Principal returns the execution principal of the call.
func (g Grant) Principal() domain.PrincipalID { return g.principal }

// Model returns the model the call may use.
func (g Grant) Model() string { return g.model }

// Endpoint returns the endpoint the call may use.
func (g Grant) Endpoint() string { return g.endpoint }

// Decision is the outcome of routing one request: a grant for each
// eligible candidate and a refusal for each other one, both in candidate
// order. Ranking the grants by health, budget and preference is left to
// credential management (P1-14); none of that can add a credential the
// decision refused.
type Decision struct {
	grants   []Grant
	refusals []KeyRefusal
}

// Grants returns a grant for each eligible candidate, in candidate order.
func (d Decision) Grants() []Grant { return slices.Clone(d.grants) }

// Refusals returns each candidate that may not serve the request, and why.
func (d Decision) Refusals() []KeyRefusal { return slices.Clone(d.refusals) }

// Decide routes the request among the candidate credentials. A candidate
// is eligible when it is bound to the request's workspace and execution
// principal, allows its model and endpoint, and its scope admits every
// note in the request ([domain.CredentialEligibility.Admits]): a general
// credential admits every note; an organization credential only a note
// whose current effective organization is its organization and whose
// every origin is that organization's. So a mixed, personal or unknown
// note in a batch leaves only general credentials. An invalid request is
// refused with an error classified [domain.ErrValidation].
func Decide(candidates []domain.CredentialEligibility, req Request) (Decision, error) {
	if err := req.check(); err != nil {
		return Decision{}, err
	}
	var d Decision
	for i := range candidates {
		c := &candidates[i]
		if reason, ok := refuse(c, req); ok {
			d.refusals = append(d.refusals, KeyRefusal{Credential: c.ID(), Reason: reason})
			continue
		}
		d.grants = append(d.grants, Grant{
			credential: *c, workspace: req.Workspace, principal: req.Principal, model: req.Model, endpoint: req.Endpoint,
		})
	}
	return d, nil
}

// refuse returns why the candidate may not serve the request, and false
// when it may.
func refuse(c *domain.CredentialEligibility, req Request) (KeyReason, bool) {
	switch {
	case c.ID().IsZero() || !c.Scope().Valid():
		return KeyInvalid, true
	case c.WorkspaceID() != req.Workspace:
		return KeyWorkspace, true
	case c.Principal() != req.Principal:
		return KeyPrincipal, true
	case !c.AllowsModel(req.Model):
		return KeyModel, true
	case !c.AllowsEndpoint(req.Endpoint):
		return KeyEndpoint, true
	}
	for _, n := range req.Notes {
		if !c.Admits(n) {
			return KeyScope, true
		}
	}
	return "", false
}

// Credentials reads the credential eligibilities of a workspace as they
// are now. The store's read transaction is one.
type Credentials interface {
	CredentialEligibilities(ctx context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error)
}

// Route reads the request workspace's credential eligibilities from creds
// and decides among them ([Decide]). It reads them at every call, so a
// credential added, narrowed or removed since the previous call is routed
// as it is now. The note origins in the request should be read in the
// same transaction.
func Route(ctx context.Context, creds Credentials, req Request) (Decision, error) {
	if err := req.check(); err != nil {
		return Decision{}, err
	}
	candidates, err := creds.CredentialEligibilities(ctx, req.Workspace)
	if err != nil {
		return Decision{}, errx.Wrap("read the credentials of workspace "+req.Workspace.String(), err)
	}
	return Decide(candidates, req)
}
