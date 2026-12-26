package application_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// memRouting holds the source access and credential records of memState.
// They follow the port as the SQLite store does: listed by ID, a taken ID
// reported as a duplicate, a connection refused unless its profile exists
// with the same owner, and a credential refused unless its execution
// principal is a member of the workspace.
type memRouting struct {
	profiles    map[domain.SourceAccessProfileID]domain.SourceAccessProfile
	connections map[domain.SourceConnectionID]domain.SourceConnection
	credentials map[domain.CredentialID]domain.CredentialEligibility
	managed     map[domain.CredentialID]application.ManagedCredential
	runs        map[domain.RunID]domain.InferenceRun
	reserved    map[domain.ReservationID]domain.Reservation
}

// clone copies the records. They are values and never changed in place,
// so copying the maps is enough; a nil map stays nil until the first
// insert.
func (r memRouting) clone() memRouting {
	return memRouting{
		profiles: maps.Clone(r.profiles), connections: maps.Clone(r.connections), credentials: maps.Clone(r.credentials),
		managed: maps.Clone(r.managed), runs: maps.Clone(r.runs), reserved: maps.Clone(r.reserved),
	}
}

// Equal reports whether r and o hold the same records. The records keep
// their fields unexported and are not comparable, so go-cmp, which calls
// this method when the tests compare states, compares their printed
// fields.
func (r memRouting) Equal(o memRouting) bool { return slices.Equal(r.printed(), o.printed()) }

func (r memRouting) printed() []string {
	var out []string
	for id := range r.profiles {
		out = append(out, fmt.Sprintf("%+v", r.profiles[id].Record()))
	}
	for id := range r.connections {
		out = append(out, fmt.Sprintf("%+v", r.connections[id].Record()))
	}
	for id := range r.credentials {
		out = append(out, fmt.Sprintf("%+v", r.credentials[id].Record()))
	}
	for id := range r.managed {
		out = append(out, fmt.Sprintf("%+v %+v", r.managed[id].Control.Record(), r.managed[id].Health.Record()))
	}
	slices.Sort(out)
	return out
}

func (tx *memTx) CredentialEligibilities(_ context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error) {
	return byID(tx.s.routing.credentials, ws, domain.CredentialEligibility.WorkspaceID, domain.CredentialEligibility.ID), nil
}

func (tx *memTx) SourceAccessProfiles(_ context.Context, ws domain.WorkspaceID) ([]domain.SourceAccessProfile, error) {
	return byID(tx.s.routing.profiles, ws, domain.SourceAccessProfile.WorkspaceID, domain.SourceAccessProfile.ID), nil
}

func (tx *memTx) SourceConnection(
	_ context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	c, ok := tx.s.routing.connections[id]
	if !ok || c.WorkspaceID() != ws {
		return domain.SourceConnection{}, application.ErrNotFound
	}
	return c, nil
}

func (tx *memTx) InsertSourceAccessProfile(_ context.Context, p domain.SourceAccessProfile) error {
	if _, ok := tx.s.routing.profiles[p.ID()]; ok {
		return application.ErrDuplicate
	}
	if tx.s.routing.profiles == nil {
		tx.s.routing.profiles = map[domain.SourceAccessProfileID]domain.SourceAccessProfile{}
	}
	tx.s.routing.profiles[p.ID()] = p
	return nil
}

func (tx *memTx) InsertSourceConnection(_ context.Context, c domain.SourceConnection) error {
	if _, ok := tx.s.routing.connections[c.ID()]; ok {
		return application.ErrDuplicate
	}
	p, ok := tx.s.routing.profiles[c.AccessProfile()]
	if !ok || p.WorkspaceID() != c.WorkspaceID() || p.Organization() != c.Organization() {
		return errors.New("memstore: the connection names no profile of its owner")
	}
	if tx.s.routing.connections == nil {
		tx.s.routing.connections = map[domain.SourceConnectionID]domain.SourceConnection{}
	}
	tx.s.routing.connections[c.ID()] = c
	return nil
}

func (tx *memTx) InsertCredentialEligibility(_ context.Context, c domain.CredentialEligibility) error {
	if _, ok := tx.s.routing.credentials[c.ID()]; ok {
		return application.ErrDuplicate
	}
	if !tx.s.members[memberKey{c.WorkspaceID(), c.Principal()}] {
		return errors.New("memstore: the execution principal is not a member of the workspace")
	}
	if tx.s.routing.credentials == nil {
		tx.s.routing.credentials = map[domain.CredentialID]domain.CredentialEligibility{}
	}
	tx.s.routing.credentials[c.ID()] = c
	return nil
}

// byID returns the records of ws in m, ordered by ID.
func byID[K comparable, V any, I interface{ String() string }](
	m map[K]V, ws domain.WorkspaceID, workspace func(V) domain.WorkspaceID, id func(V) I,
) []V {
	var out []V
	for _, v := range m {
		if workspace(v) == ws {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b V) int { return cmp.Compare(id(a).String(), id(b).String()) })
	return out
}

func (tx *memTx) ManagedCredential(
	_ context.Context, ws domain.WorkspaceID, id domain.CredentialID,
) (application.ManagedCredential, error) {
	m, ok := tx.s.routing.managed[id]
	if !ok || m.Control.WorkspaceID() != ws {
		return application.ManagedCredential{}, application.ErrNotFound
	}
	return m, nil
}

func (tx *memTx) ManagedCredentials(_ context.Context, ws domain.WorkspaceID) ([]application.ManagedCredential, error) {
	return byID(tx.s.routing.managed, ws,
		func(m application.ManagedCredential) domain.WorkspaceID { return m.Control.WorkspaceID() },
		func(m application.ManagedCredential) domain.CredentialID { return m.Control.ID() }), nil
}

func (tx *memTx) CredentialSecretRefs(context.Context) ([]string, error) {
	var out []string
	for id := range tx.s.routing.managed {
		if ref := tx.s.routing.managed[id].Control.SecretRef(); ref != "" {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out, nil
}

// InsertManagedCredential follows the port as the SQLite store does: the
// eligibility must be stored, and a control or a secret reference in use
// is a duplicate.
func (tx *memTx) InsertManagedCredential(_ context.Context, m application.ManagedCredential) error {
	id := m.Control.ID()
	if e, ok := tx.s.routing.credentials[id]; !ok || e.WorkspaceID() != m.Control.WorkspaceID() {
		return errors.New("memstore: the credential has no eligibility")
	}
	if _, ok := tx.s.routing.managed[id]; ok {
		return application.ErrDuplicate
	}
	for other := range tx.s.routing.managed {
		if ref := tx.s.routing.managed[other].Control.SecretRef(); ref != "" && ref == m.Control.SecretRef() {
			return application.ErrDuplicate
		}
	}
	if tx.s.routing.managed == nil {
		tx.s.routing.managed = map[domain.CredentialID]application.ManagedCredential{}
	}
	tx.s.routing.managed[id] = m
	return nil
}

func (tx *memTx) UpdateCredentialControl(_ context.Context, c domain.CredentialControl, expected domain.Revision) error {
	m, ok := tx.s.routing.managed[c.ID()]
	if !ok || m.Control.Revision() != expected {
		return application.ErrRevisionConflict
	}
	m.Control = c
	tx.s.routing.managed[c.ID()] = m
	return nil
}

func (tx *memTx) UpdateCredentialHealth(_ context.Context, h domain.CredentialHealth, expected domain.Revision) error {
	id := h.Record().Credential
	m, ok := tx.s.routing.managed[id]
	if !ok || m.Health.Revision() != expected {
		return application.ErrRevisionConflict
	}
	m.Health = h
	tx.s.routing.managed[id] = m
	return nil
}

func (tx *memTx) UpdateCredentialBudget(_ context.Context, b domain.CredentialBudget, expected domain.Revision) error {
	id := b.Record().Credential
	m, ok := tx.s.routing.managed[id]
	if !ok || m.Budget.Revision() != expected {
		return application.ErrRevisionConflict
	}
	m.Budget = b
	tx.s.routing.managed[id] = m
	return nil
}

func (tx *memTx) InferenceRun(_ context.Context, ws domain.WorkspaceID, id domain.RunID) (domain.InferenceRun, error) {
	r, ok := tx.s.routing.runs[id]
	if !ok || r.Record().WorkspaceID != ws {
		return domain.InferenceRun{}, application.ErrNotFound
	}
	return r, nil
}

func (tx *memTx) InsertInferenceRun(_ context.Context, r domain.InferenceRun) error {
	if _, ok := tx.s.routing.runs[r.ID()]; ok {
		return application.ErrDuplicate
	}
	if tx.s.routing.runs == nil {
		tx.s.routing.runs = map[domain.RunID]domain.InferenceRun{}
	}
	tx.s.routing.runs[r.ID()] = r
	return nil
}

func (tx *memTx) UpdateInferenceRun(_ context.Context, r domain.InferenceRun, expected domain.Revision) error {
	old, ok := tx.s.routing.runs[r.ID()]
	if !ok || old.Revision() != expected {
		return application.ErrRevisionConflict
	}
	tx.s.routing.runs[r.ID()] = r
	return nil
}

func (tx *memTx) Reservation(_ context.Context, ws domain.WorkspaceID, id domain.ReservationID) (domain.Reservation, error) {
	r, ok := tx.s.routing.reserved[id]
	if !ok || r.Record().WorkspaceID != ws {
		return domain.Reservation{}, application.ErrNotFound
	}
	return r, nil
}

func (tx *memTx) OpenReservations(context.Context) ([]domain.Reservation, error) {
	var out []domain.Reservation
	for id := range tx.s.routing.reserved {
		if r := tx.s.routing.reserved[id]; r.Record().State == domain.ReservationOpen {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b domain.Reservation) int {
		return cmp.Or(a.Record().CreatedAt.Compare(b.Record().CreatedAt), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// InsertReservation follows the port as the SQLite store does: the run
// and the credential must be stored.
func (tx *memTx) InsertReservation(_ context.Context, r domain.Reservation) error {
	rec := r.Record()
	if _, ok := tx.s.routing.runs[rec.Run]; !ok {
		return errors.New("memstore: the reservation's run is not stored")
	}
	if _, ok := tx.s.routing.managed[rec.Credential]; !ok {
		return errors.New("memstore: the reservation's credential is not stored")
	}
	if _, ok := tx.s.routing.reserved[r.ID()]; ok {
		return application.ErrDuplicate
	}
	if tx.s.routing.reserved == nil {
		tx.s.routing.reserved = map[domain.ReservationID]domain.Reservation{}
	}
	tx.s.routing.reserved[r.ID()] = r
	return nil
}

func (tx *memTx) SettleReservation(_ context.Context, r domain.Reservation) error {
	old, ok := tx.s.routing.reserved[r.ID()]
	if !ok || old.Record().State != domain.ReservationOpen {
		return application.ErrRevisionConflict
	}
	tx.s.routing.reserved[r.ID()] = r
	return nil
}
