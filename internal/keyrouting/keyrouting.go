// Package keyrouting makes the two routing decisions of
// docs/security-and-policy.md §1 that depend on whose content is
// involved: which inference credentials may process a request
// ([Decide]) and which source access profile may acquire a
// resource ([SelectProfile], [SelectAcquisition]).
//
// It is the only place either decision is made. An inference adapter
// takes a [Grant] and an acquisition job takes an [AcquisitionGrant]; both
// have unexported fields, so only this package builds them, and their zero
// values grant nothing. A Grant is bound to the notes it was decided for
// and serves one dispatch: [Grant.Redeem], with those same notes, once,
// returns a [Credential], which names the key but is not a credential
// record, so it cannot be fed back to [Decide] as a candidate.
//
// The decisions trust their inputs, so the internal/archtest call rules
// fix who may call them: only the command layer calls [Decide] and
// [SelectAcquisition], each after it read the candidates or the sources
// and the notes' origins in one read transaction
// (application.Service.RouteTasks and RouteAcquisition), and only
// [SelectAcquisition] calls [SelectProfile]; only the domain,
// the command layer and the store build credential records; and only the
// core's wiring calls [Grant.Redeem], where secret resolution (P1-14 and
// P1-15) will take the grant and the notes the dispatch sends. Only the
// core's wiring builds the command layer's service, over the store it
// opens. The import rules keep every other package away from the
// credential records, storage and the secret store, so there is no other
// way to pick a key.
//
// Neither decision keeps state. Each call decides from the records and
// origins it is given, so a change to a credential, a profile, a
// connection, an organization's personal sources setting or a note's
// organization applies to the next call. A grant is not stored.
// Revalidating work that was queued before such a change comes with the
// durable source queue (P1-07) and the flow runtime (P1-18).
//
// The package is pure: it imports only the standard library and the
// domain, so property tests can check it without a store.
package keyrouting

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Note is one note whose content an inference call carries: its ID, its
// origins as read with it ([domain.NoteOrigins]) and the content the call
// sends for it. A grant is bound to the IDs, the origins and the content
// of the notes it was decided for.
type Note struct {
	// Revision protects against edits that restore identical text.
	Revision domain.Revision
	// ID names the note, such as a task ID. The notes of a request have
	// distinct IDs.
	ID      string
	Origins domain.NoteOrigins
	// Content is what the call sends for the note.
	Content string
}

// Request is one inference call to route: who runs it, where, with which
// model and endpoint, and every note whose content it carries.
type Request struct {
	Workspace domain.WorkspaceID
	// Principal is the execution principal the call runs for.
	Principal domain.PrincipalID
	Model     string
	Endpoint  string
	// Notes are the notes of the request with their origins, read when
	// the request is built. A request built from several notes, or from
	// derived material, lists each of them.
	Notes []Note
}

// check refuses a request that names no workspace, principal, model or
// endpoint, carries no note, or a note without an ID or twice. A request
// with no note would make every organization key eligible by default, so
// it is refused rather than routed.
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
	seen := make(map[string]bool, len(r.Notes))
	for i := range r.Notes {
		id := r.Notes[i].ID
		field := "notes[" + strconv.Itoa(i) + "].id"
		switch {
		case id == "":
			return domain.Invalid(field, domain.ReasonRequired, "the note has no ID")
		case seen[id]:
			return domain.Invalid(field, domain.ReasonInvalidValue, "the request carries note "+strconv.Quote(id)+" twice")
		}
		seen[id] = true
	}
	return nil
}

// NoteDigest is the SHA-256 digest of the IDs, the origins and the
// contents of notes, in order. Each field is length-prefixed, so no two
// lists share a digest by moving bytes between fields; an origin set is
// in a fixed order already ([domain.OriginSet.Origins]).
func NoteDigest(notes []Note) [sha256.Size]byte {
	h := sha256.New()
	var buf []byte
	field := func(s string) {
		buf = binary.BigEndian.AppendUint64(buf, uint64(len(s)))
		buf = append(buf, s...)
	}
	for i := range notes {
		n := &notes[i]
		buf = buf[:0]
		field(n.ID)
		field(strconv.FormatInt(int64(n.Revision), 10))
		field(n.Origins.Effective.String())
		origins := n.Origins.Origins.Origins()
		buf = binary.BigEndian.AppendUint64(buf, uint64(len(origins)))
		for _, o := range origins {
			field(string(o.Scope))
			field(o.Organization.String())
		}
		field(n.Content)
		h.Write(buf)
	}
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

func noteIDs(notes []Note) []string {
	out := make([]string, len(notes))
	for i := range notes {
		out[i] = notes[i].ID
	}
	return out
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

// Grant lets one inference call use one credential for the notes it was
// decided for. Only [Decide] builds one; the zero Grant grants nothing.
// A grant serves one dispatch: copies share it, and [Grant.Redeem]
// succeeds once.
type Grant struct {
	credential domain.CredentialEligibility
	workspace  domain.WorkspaceID
	principal  domain.PrincipalID
	model      string
	endpoint   string
	notes      []string
	digest     [sha256.Size]byte
	spent      *atomic.Bool
}

// Errors of [Grant.Redeem].
var (
	// ErrNoGrant classifies the use of a Grant that [Decide] did not
	// build.
	ErrNoGrant = errx.NewSentinel("no credential grant")
	// ErrGrantMismatch classifies notes other than the ones a grant was
	// decided for.
	ErrGrantMismatch = errx.NewSentinel("credential grant for other notes")
	// ErrGrantSpent classifies a grant that was redeemed before.
	ErrGrantSpent = errx.NewSentinel("credential grant spent")
)

// Redeem returns the credential the grant lets a dispatch of notes use.
// The notes must be the ones the grant was decided for: the same IDs in
// the same order, with the same origins and content. The first call that
// passes that check spends the grant, for every copy of it, so a later
// call fails. It returns an error classified [ErrNoGrant] for the zero
// Grant, [ErrGrantMismatch] for other notes, which leaves the grant
// unspent, and [ErrGrantSpent] for a spent grant. The core's wiring calls
// it with exactly the notes the dispatch sends, before it resolves any
// secret; no other package may (internal/archtest).
func (g Grant) Redeem(notes []Note) (Credential, error) {
	switch {
	case g.IsZero():
		return Credential{}, errx.ClassifyNew("the grant names no credential", ErrNoGrant)
	case !slices.Equal(noteIDs(notes), g.notes) || NoteDigest(notes) != g.digest:
		return Credential{}, errx.ClassifyNew("the notes are not the ones the grant was decided for", ErrGrantMismatch)
	case !g.spent.CompareAndSwap(false, true):
		return Credential{}, errx.ClassifyNew("the grant was redeemed before", ErrGrantSpent)
	}
	return Credential{
		id: g.credential.ID(), revision: g.credential.Revision(),
		workspace: g.workspace, principal: g.principal, model: g.model, endpoint: g.endpoint,
	}, nil
}

// Credential is what a redeemed [Grant] lets one dispatch use: the ID of
// the credential, by which secret resolution finds its secret, and the
// call it was granted for. It is not a [domain.CredentialEligibility] and
// converts to none, so a holder cannot give it back to [Decide] as a
// candidate. Only Redeem builds one; the zero Credential names no key.
type Credential struct {
	id        domain.CredentialID
	revision  domain.Revision
	workspace domain.WorkspaceID
	principal domain.PrincipalID
	model     string
	endpoint  string
}

// ID returns the ID of the credential.
func (c Credential) ID() domain.CredentialID { return c.id }

// Revision identifies the credential binding the router checked.
func (c Credential) Revision() domain.Revision { return c.revision }

// IsZero reports whether c is the zero Credential.
func (c Credential) IsZero() bool { return c.id.IsZero() }

// Workspace returns the workspace of the call.
func (c Credential) Workspace() domain.WorkspaceID { return c.workspace }

// Principal returns the execution principal of the call.
func (c Credential) Principal() domain.PrincipalID { return c.principal }

// Model returns the model the call may use.
func (c Credential) Model() string { return c.model }

// Endpoint returns the endpoint the call may use.
func (c Credential) Endpoint() string { return c.endpoint }

// IsZero reports whether g is the zero Grant, which grants nothing.
func (g Grant) IsZero() bool { return g.credential.ID().IsZero() || g.spent == nil }

// CredentialID returns the ID of the credential the grant is for, so that
// credential management can rank the grants of a decision. It lets
// nothing use the credential; only [Grant.Redeem] does.
func (g Grant) CredentialID() domain.CredentialID { return g.credential.ID() }

// Notes returns the IDs of the notes the grant was decided for, in order.
func (g Grant) Notes() []string { return slices.Clone(g.notes) }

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
// order. Each grant is bound to the request's notes and spent on its own,
// so a dispatch that fails with one credential may retry with another. Ranking the grants by health, budget and preference is left to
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
// note in a batch leaves only general credentials. It trusts the
// candidates and the origins it is given, so they must come from one read
// of the store: only the command layer calls it, from
// application.Service.RouteTasks (internal/archtest). An invalid request
// is refused with an error classified [domain.ErrValidation].
func Decide(candidates []domain.CredentialEligibility, req Request) (Decision, error) {
	if err := req.check(); err != nil {
		return Decision{}, err
	}
	ids, digest := noteIDs(req.Notes), NoteDigest(req.Notes)
	var d Decision
	for i := range candidates {
		c := &candidates[i]
		if reason, ok := refuse(c, req); ok {
			d.refusals = append(d.refusals, KeyRefusal{Credential: c.ID(), Reason: reason})
			continue
		}
		d.grants = append(d.grants, Grant{
			credential: *c, workspace: req.Workspace, principal: req.Principal, model: req.Model, endpoint: req.Endpoint,
			notes: ids, digest: digest, spent: new(atomic.Bool),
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
	for i := range req.Notes {
		if !c.Admits(req.Notes[i].Origins) {
			return KeyScope, true
		}
	}
	return "", false
}

// ForCredential narrows the decision to one explicitly selected account.
// The returned grant shares the original grant's single redemption.
func (d Decision) ForCredential(id domain.CredentialID) Decision {
	for index := range d.grants {
		if d.grants[index].CredentialID() == id {
			return Decision{grants: []Grant{d.grants[index]}, refusals: d.refusals}
		}
	}
	return Decision{refusals: d.refusals}
}
