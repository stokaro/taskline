package core

// These are white-box tests: which adapters and secret stores a core gets
// from its options shows from outside only by calling a real provider.

import (
	"errors"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agentjobs"
	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/runner"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/secrets"
)

func TestChannelWiring(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	builtins := channelAdapters(Options{})
	c.Assert(builtins, qt.HasLen, 1)
	c.Assert(builtins[0].Kind(), qt.Equals, domain.ChannelTelegram)
	c.Assert(channelAdapters(Options{ChannelAdapters: []channels.Adapter{}}), qt.HasLen, 0, qt.Commentf("the options name none"))

	own, core := channels.NewMemorySecrets(), new(secrets.Memory)
	c.Assert(channelStore(Options{ChannelSecrets: own, Secrets: core}), qt.Equals, channels.SecretStore(own))
	c.Assert(channelStore(Options{Secrets: core}), qt.Equals, channels.SecretStore(channelSecrets(core)))
	c.Assert(channelStore(Options{}), qt.IsNil)

	c.Assert(channelRunner(Options{}, nil, domain.PrincipalID{}), qt.IsNil)
	c.Assert(channelControl(nil), qt.IsNil, qt.Commentf("no runner is no keeper, not a nil one"))
	c.Assert(channelControl(runner.New(runner.Config{})), qt.IsNotNil)
}

func TestSourceAdapterWiring(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	builtins, err := sourceAdapters(Options{Secrets: new(secrets.Memory)}, new(application.Service))
	c.Assert(err, qt.IsNil)
	none, err := sourceAdapters(Options{}, new(application.Service))
	c.Assert(err, qt.IsNil)
	for _, provider := range []string{"github", "gmail", "jira", "linear", "slack"} {
		_, ok := builtins.Adapter(domain.EngineAPI, provider)
		c.Check(ok, qt.IsTrue, qt.Commentf("%s", provider))
		_, ok = none.Adapter(domain.EngineAPI, provider)
		c.Check(ok, qt.IsFalse, qt.Commentf("%s without a secret store", provider))
	}
	given, err := contract.NewRegistry(fake.New(fake.Config{Provider: "notes"}))
	c.Assert(err, qt.IsNil)
	got, err := sourceAdapters(Options{Adapters: given, Secrets: new(secrets.Memory)}, new(application.Service))
	c.Assert(err, qt.IsNil)
	_, ok := got.Adapter(domain.EngineAPI, "github")
	c.Assert(ok, qt.IsFalse, qt.Commentf("the options replace the built-in adapters"))
}

func TestAnalyzerNeedsASecretStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(newNoteAnalyzer(nil, nil, "store").dispatcher, qt.IsNil)
	c.Assert(newNoteAnalyzer(nil, new(secrets.Memory), "store").dispatcher, qt.IsNotNil)
}

func TestCallCostLimitIsInclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(checkCallCost(analysisCallLimit, "analysis"), qt.IsNil)
	err := checkCallCost(analysisCallLimit+1, "draft")
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, ".*the selected notes exceed the draft budget")
}

// TestNoCredentialErrorSaysWhy: the message counts what was refused and
// what could not serve, and adds the budget and the last failure only
// when there is one.
func TestNoCredentialErrorSaysWhy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := &noCredentialError{Refused: make([]keyrouting.KeyRefusal, 2), Excluded: make([]keyrouting.Excluded, 1)}
	c.Assert(e.Error(), qt.Equals, "no credential can serve the request: 2 refused, 1 unavailable")
	e.Deferred = &domain.BudgetDeferredError{Reason: domain.DeferredCredentialBusy}
	c.Assert(e.Error(), qt.Equals,
		"no credential can serve the request: 2 refused, 1 unavailable, the budget defers the attempt: credential_busy")
	e.Deferred, e.Last = nil, errors.New("overloaded")
	c.Assert(e.Error(), qt.Equals, "no credential can serve the request: 2 refused, 1 unavailable, last attempt: overloaded")
	c.Assert(errors.Is(e, e.Last), qt.IsTrue)
}

func TestReasonOfAFailedAttempt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	class := string(inference.ClassTransient)
	for _, tc := range []struct {
		e    inference.Error
		want string
	}{
		{inference.Error{}, ""},
		{inference.Error{Code: "overloaded_error"}, ": overloaded_error"},
		{inference.Error{Code: "a sentence of the vendor"}, ""},
		{inference.Error{Status: 503}, " (HTTP 503)"},
		{inference.Error{Code: "overloaded_error", Status: 529}, ": overloaded_error (HTTP 529)"},
	} {
		tc.e.Class = inference.ClassTransient
		c.Check(reasonOf(&tc.e), qt.Equals, class+tc.want)
	}
}

func TestAnalysisDuration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(analysisDuration(), qt.Equals, 8000*time.Millisecond)
	c.Assert(strings.Contains(excerptSystem, "\n\n"), qt.IsFalse)
}

func TestAgentOnlyOnExplicitServer(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		opts   Options
		active bool
	}{
		{Options{ServerID: "server", AgentJobs: new(agentjobs.Broker)}, true},
		{Options{ServerID: "server", Secrets: new(secrets.Memory)}, false},
		{Options{AgentJobs: new(agentjobs.Broker)}, false},
		{Options{Secrets: new(secrets.Memory)}, true},
	} {
		adapters, err := sourceAdapters(tc.opts, new(application.Service))
		c.Assert(err, qt.IsNil)
		for _, engine := range []domain.AcquisitionEngine{domain.EngineMCP, domain.EngineAgentCLI} {
			_, ok := adapters.Adapter(engine, "slack")
			c.Assert(ok, qt.Equals, tc.active)
		}
	}
}
