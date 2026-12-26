package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

const ref1 = "credential/0e000000-0000-4000-8000-000000000001/a"

func newControl(c *qt.C) domain.NewCredentialControl {
	c.Helper()
	f := fixed(c)
	return domain.NewCredentialControl{
		ID: credentialID(c, 1), WorkspaceID: f.workspace, Name: "  Team key  ", Provider: domain.ProviderAnthropic,
		Priority: 10, SecretRef: ref1, At: created, By: f.owner,
	}
}

func control(c *qt.C) domain.CredentialControl {
	c.Helper()
	k, err := domain.CreateCredentialControl(newControl(c))
	c.Assert(err, qt.IsNil)
	return k
}

func TestCreateCredentialControl(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	k := control(c)
	r := k.Record()
	c.Assert(r.Name, qt.Equals, "Team key")
	c.Assert(r.Revision, qt.Equals, domain.Revision(1))
	c.Assert(k.Generation(), qt.Equals, int64(1))
	c.Assert(r.State, qt.Equals, domain.CredentialEnabled)
	c.Assert(r.CreatedAt, qt.Equals, domain.Instant(created))
	c.Assert(k.SecretRef(), qt.Equals, ref1)
	c.Assert(k.Provider(), qt.Equals, domain.ProviderAnthropic)
	c.Assert(k.Priority(), qt.Equals, 10)
	c.Assert(k.StateAt(created), qt.Equals, domain.CredentialEnabled)
}

func TestCreateCredentialControlRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*domain.NewCredentialControl)
		want   string
	}{
		{"no name", func(n *domain.NewCredentialControl) { n.Name = " " }, "name: the name is empty"},
		{"long name", func(n *domain.NewCredentialControl) { n.Name = strings.Repeat("n", 101) }, "name: .*"},
		{"unknown provider", func(n *domain.NewCredentialControl) { n.Provider = "gemini" }, `provider: unknown credential provider "gemini"`},
		{"negative priority", func(n *domain.NewCredentialControl) { n.Priority = -1 }, "priority: the priority must be 0 to 999"},
		{"priority too high", func(n *domain.NewCredentialControl) { n.Priority = 1000 }, "priority: .*"},
		{"no secret", func(n *domain.NewCredentialControl) { n.SecretRef = "" }, "secret_ref: the secret reference is missing"},
		{"bad secret byte", func(n *domain.NewCredentialControl) { n.SecretRef = "credential/a b" }, "secret_ref: .*"},
		{"long secret", func(n *domain.NewCredentialControl) { n.SecretRef = strings.Repeat("r", 129) }, "secret_ref: .*"},
		{"no ID", func(n *domain.NewCredentialControl) { n.ID = domain.CredentialID{} }, "id: the credential ID is missing"},
		{"no actor", func(n *domain.NewCredentialControl) { n.By = domain.PrincipalID{} }, "actor: .*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			in := newControl(c)
			tc.mutate(&in)
			_, err := domain.CreateCredentialControl(in)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			c.Assert(err, qt.ErrorMatches, tc.want)
		})
	}
}

func TestCredentialControlTransitions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k := control(c)
	at := created.Add(time.Hour)

	paused, err := k.Pause(at.Add(time.Hour), at, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(paused.Record().State, qt.Equals, domain.CredentialPaused)
	c.Assert(paused.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(paused.Generation(), qt.Equals, int64(2), qt.Commentf("every change by the user advances the generation"))
	c.Assert(paused.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(paused.StateAt(at), qt.Equals, domain.CredentialPaused)
	c.Assert(paused.StateAt(at.Add(time.Hour)), qt.Equals, domain.CredentialEnabled, qt.Commentf("a pause that ended is over"))
	c.Assert(k.ChangedFields(paused), qt.DeepEquals, []string{"state", "paused_until"})

	again, err := paused.Pause(at.Add(2*time.Hour), at, f.owner)
	c.Assert(err, qt.IsNil, qt.Commentf("a pause can be moved"))
	c.Assert(again.Record().PausedUntil, qt.Equals, domain.Instant(at.Add(2*time.Hour)))

	resumed, err := paused.Resume(at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(resumed.Record().State, qt.Equals, domain.CredentialEnabled)
	c.Assert(resumed.Record().PausedUntil.IsZero(), qt.IsTrue)

	disabled, err := paused.Disable(at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(disabled.Record().State, qt.Equals, domain.CredentialDisabled)
	c.Assert(disabled.Record().PausedUntil.IsZero(), qt.IsTrue)
	enabled, err := disabled.Enable(at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(enabled.Record().State, qt.Equals, domain.CredentialEnabled)

	replaced, err := disabled.ReplaceSecret("credential/x/b", at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(replaced.SecretRef(), qt.Equals, "credential/x/b")
	c.Assert(replaced.Record().State, qt.Equals, domain.CredentialDisabled, qt.Commentf("a new secret keeps the state"))
	_, err = replaced.ReplaceSecret("credential/x/b", at, f.owner)
	c.Assert(err, qt.ErrorMatches, "secret_ref: a new secret needs a new reference")

	deleted, err := paused.Delete(at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(deleted.Record().State, qt.Equals, domain.CredentialDeleted)
	c.Assert(deleted.SecretRef(), qt.Equals, "")
	c.Assert(paused.SecretRef(), qt.Equals, ref1, qt.Commentf("the old value keeps the reference to delete"))
	c.Assert(paused.ChangedFields(deleted), qt.DeepEquals, []string{"state", "paused_until", "secret_ref"})
}

func TestCredentialControlRefusesTransitions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k := control(c)
	at := created.Add(time.Hour)
	disabled, derr := k.Disable(at, f.owner)
	c.Assert(derr, qt.IsNil)
	deleted, derr := k.Delete(at, f.owner)
	c.Assert(derr, qt.IsNil)

	for _, tc := range []struct {
		name string
		do   func() error
		want string
	}{
		{"resume an enabled one", func() error { _, err := k.Resume(at, f.owner); return err }, "state: cannot resume .* enabled"},
		{"enable an enabled one", func() error { _, err := k.Enable(at, f.owner); return err }, "state: cannot enable .*"},
		{"pause a disabled one", func() error { _, err := disabled.Pause(at.Add(time.Hour), at, f.owner); return err }, "state: cannot pause .*"},
		{"disable twice", func() error { _, err := disabled.Disable(at, f.owner); return err }, "state: cannot disable .*"},
		{"delete twice", func() error { _, err := deleted.Delete(at, f.owner); return err }, "state: cannot delete .*"},
		{"enable a deleted one", func() error { _, err := deleted.Enable(at, f.owner); return err }, "state: cannot enable .*"},
		{"new secret of a deleted one", func() error {
			_, err := deleted.ReplaceSecret("credential/x/c", at, f.owner)
			return err
		}, "state: cannot replace the secret of .*"},
		{"pause into the past", func() error { _, err := k.Pause(at, at, f.owner); return err }, "until: the end of a pause .*"},
		{"bad new secret", func() error { _, err := k.ReplaceSecret("", at, f.owner); return err }, "secret_ref: .*"},
	} {
		err := tc.do()
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		c.Check(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
	_, derr = k.Resume(at, f.owner)
	c.Assert(derr, qt.ErrorIs, domain.ErrInvalidTransition)
}

func TestRestoreCredentialControl(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k := control(c)
	paused, err := k.Pause(created.Add(time.Hour), created, f.owner)
	c.Assert(err, qt.IsNil)
	for _, want := range []domain.CredentialControl{k, paused} {
		got, err := domain.RestoreCredentialControl(want.Record())
		c.Assert(err, qt.IsNil)
		c.Assert(got.Record(), qt.Equals, want.Record())
	}

	for _, tc := range []struct {
		name   string
		mutate func(*domain.CredentialControlRecord)
	}{
		{"no revision", func(r *domain.CredentialControlRecord) { r.Revision = 0 }},
		{"no generation", func(r *domain.CredentialControlRecord) { r.Generation = 0 }},
		{"unknown state", func(r *domain.CredentialControlRecord) { r.State = "asleep" }},
		{"paused without an end", func(r *domain.CredentialControlRecord) { r.State = domain.CredentialPaused }},
		{"an end without a pause", func(r *domain.CredentialControlRecord) { r.PausedUntil = created }},
		{"deleted with a secret", func(r *domain.CredentialControlRecord) { r.State = domain.CredentialDeleted }},
		{"enabled without a secret", func(r *domain.CredentialControlRecord) { r.SecretRef = "" }},
		{"empty name", func(r *domain.CredentialControlRecord) { r.Name = "" }},
		{"unknown provider", func(r *domain.CredentialControlRecord) { r.Provider = "x" }},
	} {
		r := k.Record()
		tc.mutate(&r)
		_, err := domain.RestoreCredentialControl(r)
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
	}
}

func TestCredentialControlRetry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	k := control(c)
	at := created.Add(time.Hour)

	retried, err := k.Retry(at, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(retried.Generation(), qt.Equals, k.Generation()+1, qt.Commentf("a retry starts a generation"))
	c.Assert(retried.Revision(), qt.Equals, k.Revision()+1)
	c.Assert(retried.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(k.ChangedFields(retried), qt.HasLen, 0, qt.Commentf("a retry changes no field the user sees"))

	paused, err := k.Pause(at.Add(time.Hour), at, f.owner)
	c.Assert(err, qt.IsNil)
	_, err = paused.Retry(at, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(err, qt.ErrorMatches, "state: cannot retry a credential that is paused")
	ended, err := paused.Retry(at.Add(time.Hour), f.owner)
	c.Assert(err, qt.IsNil, qt.Commentf("a pause that ended is no pause"))
	c.Assert(ended.State(), qt.Equals, domain.CredentialEnabled)
	c.Assert(ended.PausedUntil().IsZero(), qt.IsTrue)

	disabled, err := k.Disable(at, f.owner)
	c.Assert(err, qt.IsNil)
	_, err = disabled.Retry(at, f.owner)
	c.Assert(err, qt.ErrorMatches, "state: cannot retry a credential that is disabled")
	c.Assert(k.Name(), qt.Equals, "Team key")
}

// TestARelatedEditKeepsTheGeneration: an edit of the budget moves the
// revision, and an attempt in flight still reports its outcome.
func TestARelatedEditKeepsTheGeneration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	held := control(c)
	by := fixed(c).other
	edited, err := held.Edited(created.Add(time.Hour), by)
	c.Assert(err, qt.IsNil)
	r := edited.Record()
	c.Assert(r.Revision, qt.Equals, held.Record().Revision+1)
	c.Assert(r.Generation, qt.Equals, held.Record().Generation)
	c.Assert(r.UpdatedAt, qt.Equals, domain.Instant(created.Add(time.Hour)))
	c.Assert(r.UpdatedBy == by, qt.IsTrue)

	deleted, err := held.Delete(created, by)
	c.Assert(err, qt.IsNil)
	_, err = deleted.Edited(created, by)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
}
