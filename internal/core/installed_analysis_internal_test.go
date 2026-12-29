package core

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type installedFixture struct {
	*dispatchEnv
	dir, ref string
	conn     domain.SourceConnection
	query    application.RouteTasks
	account  domain.CredentialID
}

func installedFixtureFor(e *dispatchEnv, org domain.OrganizationID) *installedFixture {
	c := e.c
	c.Helper()
	added, err := e.svc.AddSource(c.Context(), e.actor, application.AddSource{
		Workspace: e.ws, Key: e.key(), Organization: org, Provider: "slack", Account: "TEAMA/UONE/one", Resources: []string{"CPLAN"},
		Engine: domain.EngineAgentCLI, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilityModelAssisted},
	})
	c.Assert(err, qt.IsNil)
	entity, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	conn := entity.Connection
	dir, err := os.MkdirTemp(c.TempDir(), "cli-profile-")
	c.Assert(err, qt.IsNil)
	ref, err := contract.SecretRef(conn.ID(), "profile")
	c.Assert(err, qt.IsNil)
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Model: "model-a", Endpoint: ipc.InstalledEndpoint + conn.ID().String(),
		Tasks: []domain.TaskID{e.task("Call the archive", e.acme)},
	}
	f := &installedFixture{dispatchEnv: e, dir: dir, conn: conn, ref: ref, query: query}
	f.addBudget("Other", domain.ProviderOpenAI, domain.OrganizationID{})
	f.account = f.addBudget("Selected", domain.ProviderOpenAI, org)
	f.configure("codex", f.account)
	return f
}

func (f *installedFixture) addBudget(name string, provider domain.CredentialProvider, org domain.OrganizationID) domain.CredentialID {
	f.c.Helper()
	created, err := f.svc.AddCredential(f.c.Context(), f.actor, application.AddCredential{
		Workspace: f.ws, Key: f.key(), Name: name, Provider: provider, Organization: org,
		Models: []string{f.query.Model}, Endpoints: []string{f.query.Endpoint}, Secret: []byte("installed-cli"),
	})
	f.c.Assert(err, qt.IsNil)
	entity, ok := created.Entity.(application.CredentialEntity)
	f.c.Assert(ok, qt.IsTrue)
	return entity.Credential.Control.ID()
}

func (f *installedFixture) configure(engine string, id domain.CredentialID) {
	f.c.Helper()
	exe := filepath.Join(f.dir, engine)
	script := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then
  case "$0" in */claude) echo '1.2.3 (Claude Code)';; *) echo 'codex-cli 1.2.3';; esac
  exit
fi
case " $* " in *" --model model-a "*) ;; *) exit 5;; esac
input=$(cat)
case "$input" in *'Call the archive'*) ;; *) exit 6;; esac
case "$input" in *'TEAMA'*|*'reader-only'*) exit 7;; esac
echo called >>"${CODEX_HOME:-${CLAUDE_CONFIG_DIR}}/calls"
echo '{"note_index":1,"quote":"Call the archive","confidence":"high"}'
`
	err := os.WriteFile(exe, []byte(script), 0o700) // #nosec G306 -- owner-only executable test fixture
	f.c.Assert(err, qt.IsNil)
	data, err := json.Marshal(map[string]any{
		"provider": "slack", "account": f.conn.Account(), "organization_id": f.conn.Organization().String(),
		"resource": "CPLAN", "endpoint": "https://example.test", "bearer": "reader-only",
		"tool": "read", "definition_sha256": strings.Repeat("a", 64), "classification": "read",
		"cli": map[string]string{"engine": engine, "home": f.dir, "executable": exe, "version": "1.2.3"}, "budget_id": id.String(),
	})
	f.c.Assert(err, qt.IsNil)
	f.c.Assert(connectorSecrets(f.store).Put(f.c.Context(), f.ref, data), qt.IsNil)
}

func (f *installedFixture) analyze() ipc.AnalysisResult {
	f.c.Helper()
	a := noteAnalyzer{svc: f.svc, dispatcher: f.d}
	result, err := a.AnalyzeNotes(f.c.Context(), f.actor, f.query)
	f.c.Assert(err, qt.IsNil)
	f.c.Assert(f.gpt.seen(), qt.HasLen, 0)
	f.c.Assert(f.claude.seen(), qt.HasLen, 0)
	f.c.Assert(f.d.installed, qt.IsNil)
	return result
}

func TestInstalledAnalysisUsesOnlyTheBoundAccount(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDispatchEnv(c)
	f := installedFixtureFor(e, e.acme)
	got := f.analyze()
	c.Assert(got.State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(got.Excerpt, qt.Equals, "Call the archive")
	c.Assert(got.ChargedTokens, qt.Equals, int64(65536))
	c.Assert(got.Attempts, qt.Equals, 1)
	c.Assert(f.standing(f.account).Budget.Record().Spent, qt.Equals, int64(65536))
	c.Assert(f.analyze().Attempts, qt.Equals, 0)
	personal := f.task("Personal", domain.OrganizationID{})
	f.query.Tasks = append(f.query.Tasks, personal)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	f.query.Tasks = f.query.Tasks[:1]
	_, err := f.svc.DisableCredential(c.Context(), f.actor, application.ChangeCredential{
		Workspace: f.ws, Key: f.key(), ID: f.account, ExpectedRevision: f.standing(f.account).Control.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	c.Assert(err, qt.IsNil)
	c.Assert(string(data), qt.Equals, "called\n")
}

func TestInstalledAnalysisRechecksBindingAndProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := installedFixtureFor(newDispatchEnv(c), domain.OrganizationID{})
	// Personal acquisition is off for Acme. A general credential may
	// still analyze the stored note, without contacting the source.
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisExcerpt)
	mismatch := f.addBudget("Mismatched", domain.ProviderOpenAI, f.acme)
	f.configure("codex", mismatch)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	f.configure("claude", f.account)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	other := f.addBudget("Another", domain.ProviderAnthropic, domain.OrganizationID{})
	f.configure("claude", other)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(f.standing(other).Budget.Record().Spent, qt.Equals, int64(65536))
	c.Assert(connectorSecrets(f.store).Delete(c.Context(), f.ref), qt.IsNil)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
}

func TestInstalledEndpointCannotUseTheHTTPDispatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := installedFixtureFor(newDispatchEnv(c), domain.OrganizationID{})
	route, err := f.svc.RouteTasks(c.Context(), f.actor, f.query)
	c.Assert(err, qt.IsNil)
	req := dispatchRequest{Workspace: f.ws, Run: f.run(100000), Model: f.query.Model, Route: route, MaxOutputTokens: 100}
	_, err = f.d.dispatch(c.Context(), req)
	c.Assert(err, qt.ErrorIs, errNoCredential)
	c.Assert(f.gpt.seen(), qt.HasLen, 0)
	c.Assert(f.standing(f.account).Budget.Record().Spent, qt.Equals, int64(0))
	a := noteAnalyzer{svc: f.svc, dispatcher: f.d}
	_, bound := bindInstalled(c.Context(), &a, f.actor, f.conn.ID(), &req, application.AnalysisCacheKey{})
	c.Assert(bound, qt.IsTrue)
	c.Assert(a.dispatcher.servesEndpoint(testEndpoint), qt.IsFalse)
	f.configure("claude", f.account)
	_, err = a.dispatcher.dispatch(c.Context(), req)
	c.Assert(err, qt.ErrorIs, application.ErrAnalysisStale)
	c.Assert(f.standing(f.account).Budget.Record().Spent, qt.Equals, int64(0))
}

func TestInstalledAnalysisChargesBadRepliesAndDoesNotCacheThem(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := installedFixtureFor(newDispatchEnv(c), domain.OrganizationID{})
	for index, response := range []string{"echo malformed", "exit 2"} {
		script := `#!/bin/sh
if [ "$1" = --version ]; then echo 'codex-cli 1.2.3'; exit; fi
cat >/dev/null
` + response
		err := os.WriteFile(filepath.Join(f.dir, "codex"), []byte(script), 0o600)
		c.Assert(err, qt.IsNil)
		got := f.analyze()
		c.Assert(got.State, qt.Equals, ipc.AnalysisIncomplete)
		c.Assert(got.Excerpt, qt.Equals, "")
		c.Assert(got.Attempts, qt.Equals, 1)
		c.Assert(got.ChargedTokens, qt.Equals, int64(65536))
		c.Assert(f.standing(f.account).Budget.Record().Spent, qt.Equals, int64(index+1)*65536)
	}
	f.configure("codex", f.account)
	c.Assert(f.analyze().State, qt.Equals, ipc.AnalysisExcerpt)
	c.Assert(f.analyze().Attempts, qt.Equals, 0)
}
