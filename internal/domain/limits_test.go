package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// The limits of this file's rules are inclusive: each test sits exactly on
// a limit, where the rule still accepts the value.

func TestBudgetLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	b := domain.NewCredentialBudget(f.workspace, credentialID(c, 1), created)
	first, err := domain.RestoreCredentialBudget(b.Record())
	c.Assert(err, qt.IsNil, qt.Commentf("the first revision"))
	c.Assert(first.Record(), qt.Equals, b.Record())
	for _, tc := range []struct {
		window   time.Duration
		tokens   int64
		inFlight int
	}{
		{domain.MinBudgetWindow, 0, 0},
		{domain.MaxBudgetWindow, domain.MaxBudgetTokens, domain.MaxInFlight},
	} {
		got, err := b.SetLimits(tc.window, tc.tokens, tc.inFlight, created)
		c.Assert(err, qt.IsNil, qt.Commentf("%+v", tc))
		stored, err := domain.RestoreCredentialBudget(got.Record())
		c.Assert(err, qt.IsNil, qt.Commentf("%+v", tc))
		c.Assert(stored.Record(), qt.Equals, got.Record())
	}

	c.Assert(domain.MaxBudgetWindow, qt.Equals, 744*time.Hour)
	c.Assert(domain.MaxRunDuration, qt.Equals, 1440*time.Minute)
}

// TestABudgetWithoutLimitsAdmitsAnAttempt: zero limits are no limits, not
// limits of nothing.
func TestABudgetWithoutLimitsAdmitsAnAttempt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	b, err := domain.NewCredentialBudget(f.workspace, credentialID(c, 1), created).Reserve(domain.MaxBudgetTokens, created)
	c.Assert(err, qt.IsNil)
	c.Assert(b.Record().Reserved, qt.Equals, domain.MaxBudgetTokens)
	c.Assert(b.Record().InFlight, qt.Equals, 1)
}

func TestRunLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	for _, in := range []domain.NewInferenceRun{
		{MaxAttempts: 1, MaxTokens: 1, Duration: time.Second},
		{MaxAttempts: domain.MaxRunAttempts, MaxTokens: domain.MaxBudgetTokens, Duration: domain.MaxRunDuration},
	} {
		in.ID, in.WorkspaceID, in.Purpose = runID(c, 1), f.workspace, domain.PurposeAnalysis
		run, err := domain.CreateInferenceRun(in, created)
		c.Assert(err, qt.IsNil, qt.Commentf("%+v", in))
		stored, err := domain.RestoreInferenceRun(run.Record())
		c.Assert(err, qt.IsNil, qt.Commentf("%+v", in))
		c.Assert(stored.Record(), qt.Equals, run.Record())

		_, err = run.Reserve(0, created)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an attempt holds something"))
		all, err := run.Reserve(in.MaxTokens, created)
		c.Assert(err, qt.IsNil, qt.Commentf("one attempt may take every token"))
		c.Assert(all.Record().Reserved, qt.Equals, in.MaxTokens)
	}
}

// TestFinalDeferrals: a run's own limits end it, while a credential's
// limits let the work wait.
func TestFinalDeferrals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	final := map[domain.BudgetDeferral]bool{
		domain.DeferredCredentialBudget: false, domain.DeferredCredentialBusy: false, domain.DeferredRunTokens: true,
		domain.DeferredRunAttempts: true, domain.DeferredRunDeadline: true,
	}
	c.Assert(domain.BudgetDeferrals(), qt.HasLen, len(final))
	for _, d := range domain.BudgetDeferrals() {
		c.Check(d.Final(), qt.Equals, final[d], qt.Commentf("%s", d))
	}
}

// TestAReservationOfAFirstGeneration: a reservation of one token under the
// first generation that is not charged yet is stored as it is.
func TestAReservationOfAFirstGeneration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id, err := domain.ParseReservationID("0a000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	r := domain.NewReservation(id, newRun(c), control(c), false, 1, created)
	c.Assert(r.Record().Generation, qt.Equals, int64(1))
	got, err := domain.RestoreReservation(r.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record(), qt.Equals, r.Record())
	for name, edit := range map[string]func(*domain.ReservationRecord){
		"no generation":     func(r *domain.ReservationRecord) { r.Generation = 0 },
		"no tokens":         func(r *domain.ReservationRecord) { r.Tokens = 0 },
		"a negative charge": func(r *domain.ReservationRecord) { r.Charged = -1 },
		"an unknown state":  func(r *domain.ReservationRecord) { r.State = "lost" },
	} {
		rec := r.Record()
		edit(&rec)
		_, err := domain.RestoreReservation(rec)
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
	}
}

func TestChannelLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newChannel(c)
	in.Name, in.Grace = strings.Repeat("a", domain.MaxClientNameLength), domain.Set(domain.MaxChannelGrace)
	in.Quiet, in.TimeZone = domain.QuietHours{Start: 0, End: 10*60 + 10}, "Europe/Prague"
	r := createChannel(c, in).Record()
	c.Assert(r.Name.String(), qt.HasLen, domain.MaxClientNameLength)
	c.Assert(r.Grace, qt.Equals, 24*time.Hour)
	c.Assert(r.Quiet.Start.String(), qt.Equals, "00:00")
	c.Assert(r.Quiet.End.String(), qt.Equals, "10:10")
	c.Assert(domain.DayMinute(23*60+59).Valid(), qt.IsTrue)
	c.Assert(domain.DayMinute(24*60).Valid(), qt.IsFalse)

	state := domain.NewChannelState()
	now := domain.Instant(created)
	state.Lease = domain.ChannelLease{Owner: strings.Repeat("x", domain.MaxLeaseOwner), Until: now}
	// "!" and "~" are the first and the last printable character.
	longest := "!" + strings.Repeat("~", domain.MaxPeerLength-1)
	state.Pairing = domain.ChannelPairing{
		Status: domain.PairingDone, Peer: domain.ChannelPeer{Conversation: longest, Sender: longest}, PairedAt: now,
	}
	c.Assert(state.Check(), qt.IsNil)
	for _, bad := range []string{longest + "~", "a b", "a\x7f", ""} {
		state.Pairing.Peer.Sender = bad
		c.Assert(state.Check(), qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%q", bad))
	}
}

// TestPairingCodeInLowerCase: the first and the last letter of the
// alphabet are read in either case too.
func TestPairingCodeInLowerCase(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	upper := strings.Repeat("AZ", len(pairingCode(c, 1).Reveal())/2)
	c.Assert(domain.ParsePairingCode(upper).Reveal(), qt.Equals, upper)
	c.Assert(domain.ParsePairingCode(strings.ToLower(upper)).Reveal(), qt.Equals, upper)
}

func TestContactLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	methods := make([]domain.ContactMethod, 0, domain.MaxContactMethods)
	for i := range byte(domain.MaxContactMethods - 1) {
		methods = append(methods, domain.ContactMethod{ID: methodID(c, i+1), Kind: domain.ContactPhone, Value: "+90 (812) 555-01.9/0"})
	}
	address := "@example.test"
	address = strings.Repeat("a", domain.MaxContactMethodLength-len(address)) + address
	methods = append(methods, domain.ContactMethod{ID: methodID(c, 99), Kind: domain.ContactEmail, Value: address})
	ct := newContact(c, methods...)
	back, err := domain.RestoreContact(ct.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record().Methods, qt.HasLen, domain.MaxContactMethods)

	stored := ct.Record()
	stored.Methods = []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactEmail}}
	_, err = domain.RestoreContact(stored)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("a method without a value"))

	// A digit at either end of the range alone makes a phone number.
	for _, digits := range []string{"0", "9"} {
		_, err := domain.NormalizeContactMethods([]domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: digits}})
		c.Assert(err, qt.IsNil, qt.Commentf("%s", digits))
	}
	for _, text := range []string{"x5", "5x"} {
		_, err := domain.NormalizeContactMethods([]domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: text}})
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", text))
	}
}

func TestWebURLHostCharacters(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, ok := range []string{"https://azAZ09.example", "https://a:1", "https://\u00e9.example:443"} {
		c.Assert(domain.CheckWebURL(ok, "url"), qt.IsNil, qt.Commentf("%q", ok))
	}
	for _, bad := range []string{"https:///a", "https://?a=1", "https://a\x7fb/", "https://a:b:80/", "https://a:80:80/"} {
		c.Assert(domain.CheckWebURL(bad, "url"), qt.ErrorIs, domain.ErrValidation, qt.Commentf("%q", bad))
	}
	// An address without an authority has an @ in its path only.
	_, err := newLink(c, domain.LinkSourceReference, "file:///notes/a@b")
	c.Assert(err, qt.IsNil)
	longest := "https://example.test/"
	longest += strings.Repeat("a", domain.MaxLinkTargetLength-len(longest))
	_, err = newLink(c, domain.LinkExternalURL, longest)
	c.Assert(err, qt.IsNil)
	_, err = newLink(c, domain.LinkExternalURL, longest+"a")
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestCredentialLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newControl(c)
	in.Priority, in.SecretRef = domain.MaxCredentialPriority, "azAZ09/._-"
	in.SecretRef += strings.Repeat("z", domain.MaxSecretRefLength-len(in.SecretRef))
	k, err := domain.CreateCredentialControl(in)
	c.Assert(err, qt.IsNil)
	c.Assert(k.Priority(), qt.Equals, domain.MaxCredentialPriority)
	in.Priority = 0
	_, err = domain.CreateCredentialControl(in)
	c.Assert(err, qt.IsNil)
	in.SecretRef += "z"
	_, err = domain.CreateCredentialControl(in)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestCredentialHealthLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, h := health(c)
	_, err := h.TakeProbe(created.Add(time.Hour), time.Minute)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition, qt.Commentf("an unknown health waits for no probe"))

	at := domain.Instant(created.Add(time.Minute))
	reason := strings.Repeat("\u00e9", domain.MaxFailureReasonLength)
	failed := outcome(c, h, domain.CredentialOutcome{Generation: 1, At: at, Failure: domain.FailureTransient, Reason: reason + "x"}, 0)
	r := failed.Record()
	c.Assert(r.LastFailureReason, qt.Equals, reason)
	c.Assert(r.RetryAfterUntil.IsZero(), qt.IsTrue, qt.Commentf("the vendor gave no hint"))
	back, err := domain.RestoreCredentialHealth(r)
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record(), qt.Equals, r)

	fixedDelay := domain.BackoffPolicy{Lower: time.Minute, Base: time.Minute, Cap: time.Minute}
	valid := domain.HealthPolicy{Network: fixedDelay, Billing: fixedDelay, ProbeLease: time.Second}
	c.Assert(valid.Check(), qt.IsNil, qt.Commentf("a cap at the lower bound"))
	c.Assert(fixedDelay.Delay(3, 0.5), qt.Equals, time.Minute)
	valid.Network.Base = 0
	c.Assert(valid.Check(), qt.IsNotNil, qt.Commentf("no base"))
}

func TestSourceConnectionLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newConnection(c)
	in.Provider = "az_09" + strings.Repeat("a", domain.MaxProviderLength-5)
	in.Resources = nil
	for i := range domain.MaxSelectedResources {
		in.Resources = append(in.Resources, "acme/"+strings.Repeat("x", i%100)+"/"+strings.Repeat("y", i/100))
	}
	conn, err := domain.CreateSourceConnection(in)
	c.Assert(err, qt.IsNil)
	c.Assert(conn.Record().Resources, qt.HasLen, domain.MaxSelectedResources)
	back, err := domain.RestoreSourceConnection(conn.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record().Provider, qt.Equals, in.Provider)
	in.Provider += "a"
	_, err = domain.CreateSourceConnection(in)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}
